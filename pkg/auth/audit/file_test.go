//go:build unix

package audit

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		name     string
		existing os.FileMode
		group    int
		want     os.FileMode
	}{
		{name: "new sidecar log", group: group, want: 0640},
		{name: "existing private sidecar log", existing: 0600, group: group, want: 0640},
		{name: "existing readable sidecar log", existing: 0640, group: group, want: 0640},
		{name: "private log", want: 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rancher-api-audit.log")
			if tc.existing != 0 {
				require.NoError(t, os.WriteFile(path, []byte("previous event\n"), 0600))
				require.NoError(t, os.Chmod(path, tc.existing))
			}

			output, err := NewFileOutput(&lumberjack.Logger{Filename: path, MaxSize: 1}, tc.group)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, output.Close()) })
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
