package git

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureFetchesOnlyStatusBranch(t *testing.T) {
	setSystemCatalog(t, "external")
	f := newWorkspace(t)
	require.NoError(t, gitCmd("clone", "--no-checkout", "--depth=1", "--no-single-branch",
		"--", "file://"+f.mockRemote, f.dir))

	require.NoError(t, gitCmd("-C", f.mockRemote, "checkout", "-b", "release/v2"))
	target := f.mockCommitRemote(t, "v2")
	f.mockCommitRemote(t, "v3")
	require.NoError(t, gitCmd("-C", f.mockRemote, "checkout", "main"))
	unrelated := f.mockCommitRemote(t, "unrelated")

	err := Ensure(nil, bundledNamespace, bundledName, bundledURL, "release/v2", target, false, nil)
	require.NoError(t, err)
	assert.Equal(t, target, f.headCommit(t, f.dir))
	assert.Error(t, gitCmd("-C", f.dir, "cat-file", "-e", unrelated), "downloaded an unrelated branch")

	// A later status without a branch must still use the original remote configuration.
	require.NoError(t, Ensure(nil, bundledNamespace, bundledName, bundledURL, "", unrelated, false, nil))
	assert.Equal(t, unrelated, f.headCommit(t, f.dir))
}

func TestEnsureInterruptedFetch(t *testing.T) {
	setSystemCatalog(t, "external")
	f := newWorkspace(t)
	require.NoError(t, gitCmd("clone", "--no-checkout", "--depth=1", "--", "file://"+f.mockRemote, f.dir))
	target := f.mockCommitRemote(t, "v2")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			err := pktline.NewEncoder(w).EncodeString("# service=git-upload-pack\n", "", target+" refs/heads/main\x00shallow\n", "")
			assert.NoError(t, err)
			return
		}
		// End the response mid-pack, after the shallow update and NAK.
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		w.Header().Set("Content-Length", "1024")
		_, err := w.Write([]byte("00000008NAK\nPACK\x00\x00\x00\x02\x00\x00\x00\x01"))
		assert.NoError(t, err)
	}))
	defer server.Close()
	require.NoError(t, gitCmd("-C", f.dir, "remote", "set-url", "origin", server.URL))

	packDir := filepath.Join(f.dir, ".git", "objects", "pack")
	other := filepath.Join(packDir, "tmp_pack_other")
	require.NoError(t, os.WriteFile(other, nil, 0o600))
	for range 2 {
		err := Ensure(nil, bundledNamespace, bundledName, bundledURL, "main", target, false, nil)
		require.ErrorContains(t, err, "unexpected EOF")
		packs, err := filepath.Glob(filepath.Join(packDir, "tmp_pack_*"))
		require.NoError(t, err)
		assert.Equal(t, []string{other}, packs)
		assert.Equal(t, f.commits["v1"], f.headCommit(t, f.dir))
	}
}
