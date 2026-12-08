package clusterregistrationtoken

import (
	"fmt"
	"net/url"
	"strings"

	v32 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/capr/installer"
	v3 "github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/rancher/pkg/systemtemplate"
)

const (
	commandFormat                                  = "kubectl apply -f %s"
	insecureCommandFormat                          = "curl --insecure -sfL %s | kubectl apply -f -"
	provisioningV2NodeCommandFormat                = "%s curl -fL %s | sudo %s sh -s - --server %s --label 'cattle.io/os=linux' --token %s%s"
	provisioningV2WindowsNodeCommandFormat         = `%s curl.exe -fL %s -o install.ps1; Set-ExecutionPolicy Bypass -Scope Process -Force; ./install.ps1 -Server %s -Label 'cattle.io/os=windows' -Token %s -Worker%s`
	provisioningV2InsecureNodeCommandFormat        = "%s curl --insecure -fL %s | sudo %s sh -s - --server %s --label 'cattle.io/os=linux' --token %s%s"
	provisioningV2InsecureWindowsNodeCommandFormat = `%s curl.exe --insecure -fL %s -o install.ps1; Set-ExecutionPolicy Bypass -Scope Process -Force; ./install.ps1 -Server %s -Label 'cattle.io/os=windows' -Token %s -Worker%s`

	tokenPlaceholder = "{token}"
)

func (h *handler) assignStatus(crt *v32.ClusterRegistrationToken) (v32.ClusterRegistrationTokenStatus, error) {
	crtStatus := crt.Status.DeepCopy()

	// Command fields embed the registration token, which is stored in a Secret
	// so that reading the CRD does not disclose it. Never persist commands with
	// a token placeholder: readers outside the Rancher API cannot substitute it
	// and end up running an invalid command. The Norman and Steve API layers
	// render the commands from the Secret instead.
	ClearCommands(crtStatus)

	return *crtStatus, nil
}

// ClearCommands removes every command field from a CRT status.
func ClearCommands(crtStatus *v32.ClusterRegistrationTokenStatus) {
	crtStatus.Command = ""
	crtStatus.InsecureCommand = ""
	crtStatus.ManifestURL = ""
	crtStatus.NodeCommand = ""
	crtStatus.InsecureNodeCommand = ""
	crtStatus.WindowsNodeCommand = ""
	crtStatus.InsecureWindowsNodeCommand = ""
}

// AssignCommands populates the command fields in a CRT status using the "{token}" placeholder.
// Callers returning commands to an authenticated API reader must use AssignCommandsWithToken
// so that the token stored in the CRT's Secret is substituted.
func AssignCommands(crtStatus *v32.ClusterRegistrationTokenStatus, cluster *v32.Cluster) (v32.ClusterRegistrationTokenStatus, error) {
	return AssignCommandsWithToken(crtStatus, cluster, tokenPlaceholder)
}

// AssignCommandsWithToken populates the command fields in a CRT status with token.
// It must only be called for responses that are already scoped to a reader allowed
// to see the CRT's token Secret.
func AssignCommandsWithToken(crtStatus *v32.ClusterRegistrationTokenStatus, cluster *v32.Cluster, token string) (v32.ClusterRegistrationTokenStatus, error) {
	return AssignCommandsWithTokenAndServerURL(crtStatus, cluster, token, settings.ServerURL.Get(), systemtemplate.CAChecksum())
}

// AssignCommandsWithTokenAndServerURL is AssignCommandsWithToken with an explicit
// Rancher server URL and CA checksum. It exists for callers outside the Rancher
// process, such as the v2prov test helpers, that read settings from the cluster
// instead of the process-wide settings cache.
func AssignCommandsWithTokenAndServerURL(crtStatus *v32.ClusterRegistrationTokenStatus, cluster *v32.Cluster, token, serverURL, checksum string) (v32.ClusterRegistrationTokenStatus, error) {
	ca := ""
	caWindows := ""
	if checksum != "" {
		ca = " --ca-checksum " + checksum
		caWindows = " -CaChecksum " + checksum
	}

	url, err := getURLForServer(serverURL, token, cluster.Name)
	if err != nil {
		return *crtStatus, err
	}

	if url == "" {
		return *crtStatus, nil
	}

	crtStatus.InsecureCommand = fmt.Sprintf(insecureCommandFormat, url)
	crtStatus.Command = fmt.Sprintf(commandFormat, url)
	crtStatus.ManifestURL = url

	rootURL, err := getRootURLForServer(serverURL)
	if err != nil {
		return *crtStatus, err
	}

	// for linux
	crtStatus.NodeCommand = fmt.Sprintf(provisioningV2NodeCommandFormat,
		AgentEnvVars(cluster, Linux),
		rootURL+installer.SystemAgentInstallPath,
		AgentEnvVars(cluster, Linux),
		rootURL,
		token,
		ca)
	crtStatus.InsecureNodeCommand = fmt.Sprintf(provisioningV2InsecureNodeCommandFormat,
		AgentEnvVars(cluster, Linux),
		rootURL+installer.SystemAgentInstallPath,
		AgentEnvVars(cluster, Linux),
		rootURL,
		token,
		ca)

	// for windows
	crtStatus.WindowsNodeCommand = fmt.Sprintf(provisioningV2WindowsNodeCommandFormat,
		AgentEnvVars(cluster, PowerShell),
		rootURL+installer.WindowsRke2InstallPath,
		rootURL,
		token,
		caWindows)
	crtStatus.InsecureWindowsNodeCommand = fmt.Sprintf(provisioningV2InsecureWindowsNodeCommandFormat,
		AgentEnvVars(cluster, PowerShell),
		rootURL+installer.WindowsRke2InstallPath,
		rootURL,
		token,
		caWindows)

	return *crtStatus, nil
}

func ShareMntCommand(nodeName, token string, cluster *v3.Cluster) ([]string, error) {
	rootURL, err := getRootURL()
	if err != nil {
		return []string{""}, err
	}

	cmd := []string{
		"--no-register", "--only-write-certs",
		"--node-name", nodeName,
		"--server", rootURL,
		"--token", token,
	}

	ca := systemtemplate.CAChecksum()
	if ca != "" {
		cmd = append(cmd, fmt.Sprintf("--ca-checksum %s", ca))
	}

	return cmd, nil
}

func getRootURL() (string, error) {
	return getRootURLForServer(settings.ServerURL.Get())
}

func getRootURLForServer(serverURL string) (string, error) {
	u, err := url.Parse(serverURL)
	if err != nil {
		return "", err
	}

	u.Path = ""
	return u.String(), nil
}

func getURL(token, clusterID string) (string, error) {
	return getURLForServer(settings.ServerURL.Get(), token, clusterID)
}

func getURLForServer(serverURL, token, clusterID string) (string, error) {
	if serverURL == "" {
		return "", nil
	}
	path := "/v3/import/" + token + "_" + clusterID + ".yaml"
	u, err := url.Parse(serverURL)
	if err != nil {
		return "", err
	}

	u.Path = path
	result := u.String()

	// Unescape the {token} placeholder that was auto-encoded by url.String()
	result = strings.ReplaceAll(result, "%7Btoken%7D", "{token}")
	return result, nil
}
