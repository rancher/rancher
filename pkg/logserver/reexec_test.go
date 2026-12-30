package logserver

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

func TestChangeLogLevel(t *testing.T) {
	origLevel := logrus.GetLevel()
	defer logrus.SetLevel(origLevel)

	socketPath := filepath.Join(t.TempDir(), "test-log.sock")

	s := &Server{SocketLocation: socketPath}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/loglevel", s.loglevel)

	listener, err := net.Listen("unix", socketPath)
	require.NoError(t, err)

	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	defer server.Close()

	t.Run("GET current loglevel", func(t *testing.T) {
		logrus.SetLevel(logrus.InfoLevel)

		out, err := changeLogLevel(context.Background(), logLevelOptions{
			socketLocation: socketPath,
		})
		require.NoError(t, err)
		require.Equal(t, "info\n", out)
	})

	t.Run("POST set loglevel to debug", func(t *testing.T) {
		logrus.SetLevel(logrus.InfoLevel)

		out, err := changeLogLevel(context.Background(), logLevelOptions{
			socketLocation: socketPath,
			level:          "debug",
		})
		require.NoError(t, err)
		require.Equal(t, "OK\n", out)
		require.Equal(t, logrus.DebugLevel, logrus.GetLevel())
	})

	t.Run("POST set invalid loglevel", func(t *testing.T) {
		out, err := changeLogLevel(context.Background(), logLevelOptions{
			socketLocation: socketPath,
			level:          "not-a-level",
		})
		require.Error(t, err)
		require.Contains(t, out, "Failed to parse loglevel")
	})

	t.Run("Connection error on missing socket", func(t *testing.T) {
		_, err := changeLogLevel(context.Background(), logLevelOptions{
			socketLocation: filepath.Join(t.TempDir(), "missing.sock"),
		})
		require.Error(t, err)
	})
}
