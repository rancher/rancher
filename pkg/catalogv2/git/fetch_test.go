package git

import (
	"bytes"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fetchTestRepoName = "rancher-charts"

// smartGitHandler serves a git repository over the smart HTTP protocol using the local git binary.
type smartGitHandler struct {
	repoDir      string
	truncatePack bool
}

func (h *smartGitHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cmd := exec.Command("git", "upload-pack", "--stateless-rpc", "--advertise-refs", h.repoDir)
		if proto := r.Header.Get("Git-Protocol"); proto != "" {
			cmd.Env = append(os.Environ(), "GIT_PROTOCOL="+proto)
		}
		out, err := cmd.Output()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = io.WriteString(w, "001e# service=git-upload-pack\n0000")
		_, _ = w.Write(out)
	case http.MethodPost:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cmd := exec.Command("git", "upload-pack", "--stateless-rpc", h.repoDir)
		cmd.Stdin = bytes.NewReader(body)
		if proto := r.Header.Get("Git-Protocol"); proto != "" {
			cmd.Env = append(os.Environ(), "GIT_PROTOCOL="+proto)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			http.Error(w, stderr.String(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		if h.truncatePack && len(out) > 16 {
			out = out[:len(out)/2]
			w.Header().Set("Content-Length", strconv.Itoa(len(out)))
		}
		_, _ = w.Write(out)
	default:
		http.NotFound(w, r)
	}
}

type fetchTestFixture struct {
	root         string
	localDir     string
	gitURL       string
	targetCommit string
	otherCommit  string
	server       *httptest.Server
}

func newFetchTestFixture(t *testing.T, truncatePack bool) *fetchTestFixture {
	t.Helper()

	root := t.TempDir()
	work := filepath.Join(root, "work")
	require.NoError(t, os.MkdirAll(work, 0o755))
	t.Chdir(work)

	upstream := filepath.Join(root, "upstream.git")
	require.NoError(t, gitCmd("init", "--bare", "-b", "release", upstream))

	seed := filepath.Join(root, "seed")
	require.NoError(t, gitCmd("clone", "file://"+upstream, seed))
	configureGitUser(t, seed)

	require.NoError(t, os.WriteFile(filepath.Join(seed, "chart.yaml"), []byte("old"), 0o644))
	require.NoError(t, gitCmd("-C", seed, "add", "chart.yaml"))
	require.NoError(t, gitCmd("-C", seed, "commit", "-m", "old"))
	oldCommit, err := gitOutput("-C", seed, "rev-parse", "HEAD")
	require.NoError(t, err)
	require.NoError(t, gitCmd("-C", seed, "push", "origin", "release"))

	handler := &smartGitHandler{repoDir: upstream, truncatePack: truncatePack}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	gitURL := server.URL + "/repo.git"

	localDir := RepoDir("", fetchTestRepoName, gitURL)
	require.NoError(t, os.MkdirAll(filepath.Dir(localDir), 0o755))
	require.NoError(t, gitCmd("clone", "--no-checkout", "--depth", "1", "--branch", "release", "file://"+upstream, localDir))
	require.NoError(t, gitCmd("-C", localDir, "remote", "set-url", "origin", gitURL))
	require.NoError(t, gitCmd("-C", localDir, "config", "--replace-all", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"))

	targetPayload := []byte("target")
	if truncatePack {
		targetPayload = make([]byte, 512*1024)
		_, err := rand.Read(targetPayload)
		require.NoError(t, err)
	}
	require.NoError(t, os.WriteFile(filepath.Join(seed, "target.bin"), targetPayload, 0o644))
	require.NoError(t, gitCmd("-C", seed, "add", "target.bin"))
	require.NoError(t, gitCmd("-C", seed, "commit", "-m", "target"))
	targetCommit, err := gitOutput("-C", seed, "rev-parse", "HEAD")
	require.NoError(t, err)
	require.NoError(t, gitCmd("-C", seed, "push", "origin", "release"))

	require.NoError(t, gitCmd("-C", seed, "checkout", "-b", "other", oldCommit))
	require.NoError(t, os.WriteFile(filepath.Join(seed, "other.yaml"), []byte("other"), 0o644))
	require.NoError(t, gitCmd("-C", seed, "add", "other.yaml"))
	require.NoError(t, gitCmd("-C", seed, "commit", "-m", "other"))
	otherCommit, err := gitOutput("-C", seed, "rev-parse", "HEAD")
	require.NoError(t, err)
	require.NoError(t, gitCmd("-C", seed, "push", "origin", "other"))

	return &fetchTestFixture{
		root:         root,
		localDir:     localDir,
		gitURL:       gitURL,
		targetCommit: targetCommit,
		otherCommit:  otherCommit,
		server:       server,
	}
}

func configureGitUser(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, gitCmd("-C", dir, "config", "user.name", "test"))
	require.NoError(t, gitCmd("-C", dir, "config", "user.email", "test@example.com"))
	require.NoError(t, gitCmd("-C", dir, "config", "commit.gpgsign", "false"))
}

func TestEnsureFetchToCommitScopesToRelevantBranch(t *testing.T) {
	f := newFetchTestFixture(t, false)

	require.NoError(t, Ensure(nil, "", fetchTestRepoName, f.gitURL, f.targetCommit, false, nil))

	head, err := gitOutput("-C", f.localDir, "rev-parse", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, f.targetCommit, head)

	_, err = gitOutput("-C", f.localDir, "cat-file", "-e", f.otherCommit)
	assert.Error(t, err, "fetching a commit should not download unrelated branches")

	_, err = gitOutput("-C", f.localDir, "show-ref", "--verify", "refs/remotes/origin/other")
	assert.Error(t, err, "fetching a commit should not update unrelated remote refs")
}

func TestEnsureFailedFetchRemovesTempPackFiles(t *testing.T) {
	f := newFetchTestFixture(t, true)

	err := Ensure(nil, "", fetchTestRepoName, f.gitURL, f.targetCommit, false, nil)
	require.Error(t, err)

	packDir := filepath.Join(f.localDir, ".git", "objects", "pack")
	entries, readErr := os.ReadDir(packDir)
	require.NoError(t, readErr)
	var tempPacks []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "tmp_pack_") {
			tempPacks = append(tempPacks, entry.Name())
		}
	}
	assert.Empty(t, tempPacks, "failed fetch should not leave temporary pack files behind")
}
