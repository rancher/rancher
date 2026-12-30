package main

import (
	"context"
	"log"
	"net/http"
	_ "net/http/pprof"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ehazlett/simplelog"
	"github.com/moby/sys/reexec"
	_ "github.com/rancher/norman/controller"
	"github.com/rancher/norman/pkg/kwrapper/k8s"
	"github.com/rancher/rancher/pkg/data/management"
	"github.com/rancher/rancher/pkg/logserver"
	"github.com/rancher/rancher/pkg/rancher"
	"github.com/rancher/rancher/pkg/version"
	"github.com/rancher/wrangler/v3/pkg/signals"
	"github.com/sirupsen/logrus"
	"github.com/urfave/cli/v3"
)

var (
	profileAddress = "localhost:6060"
	kubeConfig     string
)

func main() {
	management.RegisterPasswordResetCommand()
	management.RegisterEnsureDefaultAdminCommand()
	if reexec.Init() {
		return
	}

	os.Unsetenv("SSH_AUTH_SOCK")
	os.Unsetenv("SSH_AGENT_PID")

	if dm := os.Getenv("CATTLE_DEV_MODE"); dm != "" {
		if dir, err := os.Getwd(); err == nil {
			dmPath := filepath.Join(dir, "management-state", "bin")
			os.MkdirAll(dmPath, 0700)
		}
	}

	var config rancher.Options

	app := &cli.Command{
		Version: version.FriendlyVersion(),
		Usage:   "Complete container management platform",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "kubeconfig",
				Usage:       "Kube config for accessing k8s cluster",
				Sources:     cli.EnvVars("KUBECONFIG"),
				Destination: &kubeConfig,
			},
			&cli.BoolFlag{
				Name:        "debug",
				Usage:       "Enable debug logs",
				Destination: &config.Debug,
			},
			&cli.BoolFlag{
				Name:        "trace",
				Usage:       "Enable trace logs",
				Destination: &config.Trace,
			},
			&cli.StringFlag{
				Name:        "add-local",
				Usage:       "Add local cluster (true, false)",
				Value:       "true",
				Destination: &config.AddLocal,
				Hidden:      true,
			},
			&cli.IntFlag{
				Name:        "http-listen-port",
				Usage:       "HTTP listen port",
				Value:       8080,
				Destination: &config.HTTPListenPort,
			},
			&cli.IntFlag{
				Name:        "https-listen-port",
				Usage:       "HTTPS listen port",
				Value:       8443,
				Destination: &config.HTTPSListenPort,
			},
			&cli.StringFlag{
				Name:        "k8s-mode",
				Usage:       "Mode to run or access k8s API server for management API (embedded, external, auto)",
				Value:       "auto",
				Destination: &config.K8sMode,
			},
			&cli.StringFlag{
				Name:  "log-format",
				Usage: "Log formatter used (json, text, simple)",
				Value: "simple",
			},
			&cli.StringSliceFlag{
				Name:    "acme-domain",
				Sources: cli.EnvVars("ACME_DOMAIN"),
				Usage:   "Domain to register with LetsEncrypt",
				// v3 disables trimming for string slices by default; v1
				// trimmed the space around comma-separated values.
				Config:      cli.StringConfig{TrimSpace: true},
				Destination: &config.ACMEDomains,
			},
			&cli.BoolFlag{
				Name:        "no-cacerts",
				Usage:       "Skip CA certs population in settings when set to true",
				Destination: &config.NoCACerts,
			},
			&cli.StringFlag{
				Name:        "audit-log-path",
				Sources:     cli.EnvVars("AUDIT_LOG_PATH"),
				Value:       "/var/log/auditlog/rancher-api-audit.log",
				Usage:       "Log path for Rancher Server API. Default path is /var/log/auditlog/rancher-api-audit.log",
				Destination: &config.AuditLogPath,
			},
			&cli.IntFlag{
				Name:        "audit-log-group",
				Value:       -1,
				Sources:     cli.EnvVars("AUDIT_LOG_GROUP"),
				Usage:       "Numeric group ID that is given read access (mode 0640) to the audit log file, e.g. for a non-root log collector sidecar. A negative value disables group sharing and keeps the file owner-only",
				Destination: &config.AuditLogGroup,
			},
			&cli.IntFlag{
				Name:        "audit-log-maxage",
				Value:       10,
				Sources:     cli.EnvVars("AUDIT_LOG_MAXAGE"),
				Usage:       "Defined the maximum number of days to retain old audit log files",
				Destination: &config.AuditLogMaxage,
			},
			&cli.IntFlag{
				Name:        "audit-log-maxbackup",
				Value:       10,
				Sources:     cli.EnvVars("AUDIT_LOG_MAXBACKUP"),
				Usage:       "Defines the maximum number of audit log files to retain",
				Destination: &config.AuditLogMaxbackup,
			},
			&cli.IntFlag{
				Name:        "audit-log-maxsize",
				Value:       100,
				Sources:     cli.EnvVars("AUDIT_LOG_MAXSIZE"),
				Usage:       "Defines the maximum size in megabytes of the audit log file before it gets rotated, default size is 100M",
				Destination: &config.AuditLogMaxsize,
			},
			&cli.IntFlag{
				Name:        "audit-level",
				Value:       0,
				Sources:     cli.EnvVars("AUDIT_LEVEL"),
				Usage:       "Audit log level: 0 - audit log event metadata, 1 - log metadata and headers, 2 - log event metadata, headers, and request body, 3 - log event metadata, headers, request body, and response body",
				Destination: &config.AuditLogLevel,
			},
			&cli.BoolFlag{
				Name:        "enable-audit-log",
				Usage:       "enable the rancher audit log system",
				Sources:     cli.EnvVars("AUDIT_LOG_ENABLED"),
				Destination: &config.AuditLogEnabled,
			},
			&cli.BoolFlag{
				Name:        "audit-exclude-groups",
				Usage:       "Indicates that user groups should not be logged in the auditing, this can reduce the bandwidth",
				Sources:     cli.EnvVars("AUDIT_EXCLUDE_GROUPS"),
				Destination: &config.AuditLogExcludeGroups,
			},
			&cli.StringFlag{
				Name:        "profile-listen-address",
				Value:       "127.0.0.1:6060",
				Usage:       "Address to listen on for profiling",
				Destination: &profileAddress,
			},
			&cli.StringFlag{
				Name:        "features",
				Sources:     cli.EnvVars("CATTLE_FEATURES"),
				Value:       "",
				Usage:       "Declare specific feature values on start up. Example: \"kontainer-driver=true\" - kontainer driver feature will be enabled despite false default value",
				Destination: &config.Features,
			},
			&cli.DurationFlag{
				Name:        "aggregation-registration-timeout",
				Sources:     cli.EnvVars("AGGREGATION_REGISTRATION_TIMEOUT"),
				Value:       time.Minute * 5,
				Usage:       "Declare a different timeout duration when waiting to registration requests from the aggregation layer",
				Destination: &config.AggregationRegistrationTimeout,
			},
			&cli.StringFlag{
				Name:        "rancher-namespaces",
				Sources:     cli.EnvVars("RANCHER_NAMESPACES_OPTIONS"),
				Usage:       "Configuration for rancher namespace labels and annotations",
				Destination: &config.RancherNamespaceOptions,
			},
		},
	}

	app.Action = func(_ context.Context, cmd *cli.Command) error {
		// enable profiler
		if profileAddress != "" {
			go func() {
				log.Println(http.ListenAndServe(profileAddress, nil))
			}()
		}
		config.ACMEDomains = mergeEnvACMEDomains(config.ACMEDomains, os.Getenv("ACME_DOMAIN"))
		initLogs(cmd, config)
		return run(cmd, config)
	}

	if err := app.Run(context.Background(), os.Args); err != nil {
		logrus.Fatal(err)
	}
}

// mergeEnvACMEDomains restores the v1 behavior of combining ACME_DOMAIN with
// --acme-domain, as cli v3 ignores the env source once the flag is given. The
// environment domains come first, matching the order v1 produced.
func mergeEnvACMEDomains(flagValues []string, env string) []string {
	domains := make([]string, 0, len(flagValues)+1)
	seen := make(map[string]struct{}, len(flagValues)+1)

	add := func(domain string) {
		domain = strings.TrimSpace(domain)
		if domain == "" {
			return
		}
		if _, ok := seen[domain]; ok {
			return
		}
		seen[domain] = struct{}{}
		domains = append(domains, domain)
	}

	for _, domain := range strings.Split(env, ",") {
		add(domain)
	}
	for _, domain := range flagValues {
		add(domain)
	}

	return domains
}

func initLogs(c *cli.Command, cfg rancher.Options) {
	switch c.String("log-format") {
	case "simple":
		logrus.SetFormatter(&simplelog.StandardFormatter{})
	case "text":
		logrus.SetFormatter(&logrus.TextFormatter{})
	case "json":
		logrus.SetFormatter(&logrus.JSONFormatter{})
	}
	logrus.SetOutput(os.Stdout)
	if cfg.Debug {
		logrus.SetLevel(logrus.DebugLevel)
		logrus.Debugf("Loglevel set to [%v]", logrus.DebugLevel)
	}
	if cfg.Trace {
		logrus.SetLevel(logrus.TraceLevel)
		logrus.Tracef("Loglevel set to [%v]", logrus.TraceLevel)
	}

	logserver.StartServerWithDefaults()
}

func run(_ *cli.Command, cfg rancher.Options) error {
	logrus.Infof("Rancher version %s is starting", version.FriendlyVersion())
	ctx := signals.SetupSignalContext()

	if cfg.AddLocal != "true" && cfg.AddLocal != "auto" {
		logrus.Fatal("add-local flag must be set to 'true', see Rancher 2.5.0 release notes for more information")
	}

	embedded, clientConfig, err := k8s.GetConfig(ctx, cfg.K8sMode, kubeConfig)
	if err != nil {
		return err
	}
	cfg.Embedded = embedded
	cfg.LocalUserPasswordsNamespace = true
	logrus.Infof("Rancher arguments %+v", cfg)

	os.Unsetenv("KUBECONFIG")

	server, err := rancher.New(ctx, clientConfig, &cfg)
	if err != nil {
		return err
	}

	return server.ListenAndServe(ctx)
}
