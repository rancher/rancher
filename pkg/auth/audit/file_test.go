//go:build unix

package audit

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	auditlogv1 "github.com/rancher/rancher/pkg/apis/auditlog.cattle.io/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/natefinch/lumberjack.v2"
)

func TestAuditLogFilePermissions(t *testing.T) {
	group := os.Getegid()
	if group == 0 {
		group = 65534
	}
	for _, tc := range []struct {
		name          string
		existing      os.FileMode
		missingParent bool
		group         int
		want          os.FileMode
	}{
		{name: "new sidecar log", group: group, want: 0640},
		{name: "new sidecar log with missing directories", missingParent: true, group: group, want: 0640},
		{name: "existing private sidecar log", existing: 0600, group: group, want: 0640},
		{name: "existing readable sidecar log", existing: 0640, group: group, want: 0640},
		{name: "private log", want: 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			dir := base
			if tc.missingParent {
				dir = filepath.Join(base, "audit", "nested")
			}
			path := filepath.Join(dir, "rancher-api-audit.log")
			if tc.existing != 0 {
				require.NoError(t, os.WriteFile(path, []byte("previous event\n"), 0600))
				require.NoError(t, os.Chmod(path, tc.existing))
			}

			output, err := NewFileOutput(&lumberjack.Logger{Filename: path, MaxSize: 1}, tc.group)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, output.Close()) })
			if tc.missingParent {
				for parent := dir; parent != base; parent = filepath.Dir(parent) {
					info, err := os.Stat(parent)
					require.NoError(t, err)
					assert.Equal(t, os.FileMode(0710), info.Mode().Perm())
					assert.Equal(t, uint32(tc.group), info.Sys().(*syscall.Stat_t).Gid)
				}
				info, err := os.Stat(base)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0700), info.Mode().Perm())
			}
			writer, err := NewWriter(output, WriterOptions{DefaultPolicyLevel: auditlogv1.LevelRequestResponse})
			require.NoError(t, err)

			handler := NewAuditLogMiddleware(writer)(newSizedResponseHandler(600*1024, http.StatusOK))
			for i := range 2 {
				req := newTestRequest(http.MethodGet, "/v3/clusters", nil)
				response := httptest.NewRecorder()
				response.Header().Set("Content-Type", "application/json")
				handler.ServeHTTP(response, req)
				require.Equal(t, http.StatusOK, response.Code)

				info, err := os.Stat(path)
				require.NoError(t, err)
				assert.Equalf(t, tc.want, info.Mode().Perm(), "audit log mode after request %d: got %04o, want %04o", i+1, info.Mode().Perm(), tc.want)
				if tc.group != 0 {
					assert.Equal(t, uint32(tc.group), info.Sys().(*syscall.Stat_t).Gid)
				}

				record, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.True(t, strings.Contains(string(record), `"requestURI":"/v3/clusters"`), "audit event missing from active log")
				assert.Equal(t, tc.existing != 0 && i == 0, strings.HasPrefix(string(record), "previous event\n"))
			}

			backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "rancher-api-audit-*.log"))
			require.NoError(t, err)
			require.Len(t, backups, 1)
		})
	}
}

func TestAuditLogGroupPermissionFailureDoesNotFailWrites(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can set a group it does not belong to")
	}
	groups, err := os.Getgroups()
	require.NoError(t, err)
	groups = append(groups, os.Getegid())
	group := 65534
	for slices.Contains(groups, group) {
		group++
	}

	path := filepath.Join(t.TempDir(), "rancher-api-audit.log")
	output, err := NewFileOutput(&lumberjack.Logger{Filename: path, MaxSize: 1}, group)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, output.Close()) })

	// The second write rotates. Neither the initial chown failure nor the
	// permission repair failure after rotation should be reported as write errors.
	for _, fill := range []byte{'a', 'b'} {
		payload := bytes.Repeat([]byte{fill}, 600*1024)
		n, err := output.Write(payload)
		require.NoError(t, err)
		assert.Equal(t, len(payload), n)
		record, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(payload, record), "audit entry missing after the write")
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	}

	n, err := output.Write(make([]byte, 1024*1024+1))
	require.ErrorContains(t, err, "exceeds maximum file size")
	assert.Zero(t, n)
}

func TestAuditLogFilePermissionsAfterReopen(t *testing.T) {
	group := os.Getegid()
	if group == 0 {
		group = 65534
	}
	path := filepath.Join(t.TempDir(), "rancher-api-audit.log")
	output, err := NewFileOutput(&lumberjack.Logger{Filename: path, MaxSize: 1}, group)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, output.Close()) })

	const initial = "prior entry"
	n, err := output.Write([]byte(initial))
	require.NoError(t, err)
	require.Equal(t, len(initial), n)
	require.NoError(t, output.Close())

	// Lumberjack's first write after opening rotates at the exact size limit.
	writeSize := 1024*1024 - len(initial)
	n, err = output.Write(make([]byte, writeSize))
	require.NoError(t, err)
	require.Equal(t, writeSize, n)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, int64(writeSize), info.Size())
	assert.Equal(t, os.FileMode(0640), info.Mode().Perm())
	assert.Equal(t, uint32(group), info.Sys().(*syscall.Stat_t).Gid)
}
