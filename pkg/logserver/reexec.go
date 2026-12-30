package logserver

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"

	"github.com/moby/sys/reexec"
	"github.com/urfave/cli/v3"
)

// RegisterLogLevelCommand registers the loglevel command with reexec.
// This is a replacement for a shell script that used `curl` for performing the POST request.
// See: https://github.com/rancher/rancher/blob/v2.15.0/package/loglevel
func RegisterLogLevelCommand() {
	reexec.Register("/usr/bin/loglevel", logLevel)
	reexec.Register("loglevel", logLevel)
}

func logLevel() {
	var opts logLevelOptions
	app := &cli.Command{
		Name:        "loglevel",
		Usage:       "Dynamically change loglevel",
		Description: "Dynamically change loglevel via unix socket",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "set",
				Usage:       "Set loglevel",
				Destination: &opts.level,
			},
			&cli.StringFlag{
				Name:        "socket-location",
				Usage:       "Socket location",
				Value:       DefaultSocketLocation,
				Sources:     cli.EnvVars("LOG_SOCKET_LOCATION"),
				Destination: &opts.socketLocation,
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			out, err := changeLogLevel(ctx, opts)
			if err != nil {
				if out != "" {
					fmt.Fprint(os.Stderr, out)
				}
				return err
			}
			fmt.Fprint(os.Stdout, out)
			return nil
		},
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if err := app.Run(ctx, os.Args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// logLevelOptions contains the options for querying or updating the log level.
type logLevelOptions struct {
	socketLocation string
	level          string
}

// changeLogLevel connects to the logserver unix socket to query or update the log level.
func changeLogLevel(ctx context.Context, opts logLevelOptions) (string, error) {
	if opts.socketLocation == "" {
		return "", fmt.Errorf("socket location is empty")
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", opts.socketLocation)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	const logserverURL = "http://unix/v1/loglevel"
	var (
		req *http.Request
		err error
	)
	if opts.level != "" {
		// Set a new log level with a POST request
		form := url.Values{"level": []string{opts.level}}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, logserverURL, strings.NewReader(form.Encode()))
		if err != nil {
			return "", fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		// Read the current loglevel with a GET request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, logserverURL, nil)
		if err != nil {
			return "", fmt.Errorf("failed to create request: %w", err)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		return string(body), fmt.Errorf("server returned %s", resp.Status)
	}

	return string(body), nil
}
