package imported

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/capr"
	"github.com/rancher/rancher/tests/v2prov/clients"
	"github.com/rancher/rancher/tests/v2prov/cluster"
	"github.com/rancher/rancher/tests/v2prov/defaults"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilwait "k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
)

const (
	// mcmDisabledFeatures is the feature set Harvester runs its embedded Rancher with.
	mcmDisabledFeatures = "multi-cluster-management=false,multi-cluster-management-agent=false,managed-system-upgrade-controller=false,crt-token-ttl-rotation=false"

	// harvesterNodeLabel marks a node as Harvester's. The kubernetes provider detector reports a cluster with
	// such a node as Harvester, which is what an embedded Rancher only installs system-upgrade-controller for.
	harvesterNodeLabel = "harvesterhci.io/managed"

	// downstreamRancherUnit is the systemd unit the downstream Rancher runs as on the init node.
	downstreamRancherUnit = "v2prov-rancher"
	// downstreamRancherBinary is where the repository's rancher binary is copied to on the init node.
	downstreamRancherBinary = "/opt/v2prov-rancher/bin/rancher"
	// downstreamRancherHTTPSPort is Rancher's default --https-listen-port.
	downstreamRancherHTTPSPort = 8443

	// downstreamRancherStartTimeout bounds the downstream Rancher coming up, including the download of
	// the charts repo and the rancher-webhook install.
	downstreamRancherStartTimeout = 15 * time.Minute
	// readySoakDuration is how long both Ready conditions are held under watch after each step. It spans
	// several runs of the 15 second cluster connected checker, which recalculates Ready on every cluster
	// it updates.
	readySoakDuration = 3 * time.Minute
)

var (
	// mcmOnlyConditions are only ever set True by the managementuser controllers, which run only with MCM
	// enabled. Without MCM, nothing would resolve them, so the downstream local cluster must not have them.
	mcmOnlyConditions = []string{
		string(v3.ClusterConditionPreBootstrapped),
		string(v3.ClusterConditionProbeSucceeded),
		string(v3.ClusterConditionControllersRunning),
	}

	mgmtClusterGVR = schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "clusters"}
	mgmtFeatureGVR = schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "features"}
)

// Test_Imported_Operation_SetD_ImportedMCMDisabledRancher imports a cluster that runs its own Rancher with
// multi-cluster management disabled, the way a Harvester cluster does, and checks that neither Rancher
// stops considering its view of the cluster Ready:
//
//   - the downstream Rancher's "local" management cluster must reach Ready, and never leave it. With
//     MCM disabled, the managementuser handlers that set PreBootstrapped, ProbeSucceeded and
//     ControllersRunning to True do not run. Rancher used to add those conditions as Unknown anyway and
//     wait on them when summarizing Ready, so local was created Ready, dropped to Unknown on the first
//     connectivity check, and never became Ready again. The local cluster must not have those
//     conditions at all, and the test fails as soon as it sees one.
//   - the downstream Rancher must detect its local cluster as Harvester, and install system-upgrade-
//     controller for it, which Harvester relies on to bootstrap its first node. The provider detector used to
//     wait for ProbeSucceeded, which never comes without MCM, so the provider was never detected and
//     system-upgrade-controller, which is only installed for a Harvester local cluster, never was. The
//     node is labeled as a Harvester node before the downstream Rancher starts.
//   - the upstream Rancher's management cluster for the import must reach Ready, and never leave it.
//
// Both conditions are watched from before the import until the end of the test, so a flip in between
// fails it even if Ready is True again by the time it is looked at. Midway, the downstream Rancher is
// restarted, to check that starting up with the upstream's agent installed neither turns MCM back on
// (Rancher used to migrate MCM to enabled at startup) nor knocks the local cluster out of Ready.
//
// The downstream Rancher is this repository's bin/rancher, copied onto the init node and run as a
// systemd service against the downstream cluster's kubeconfig. That is the binary the upstream Rancher
// runs from, so both sides run the code under test without an image having to be built and pushed for
// the server. The binary is streamed in over exec and the downstream API is reached through a port
// forward to the node pod, so neither the host cluster's filesystem nor its pod network has to be
// reachable from the test, as they are not with k3d.
func Test_Imported_Operation_SetD_ImportedMCMDisabledRancher(t *testing.T) {
	cs, err := clients.New()
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	hostBinary := hostRancherBinary(t)
	distro := capr.GetRuntime(defaults.SomeK8sVersion)

	ctx, cancel := context.WithCancel(cs.Ctx)
	defer cancel()

	var downstream *downstreamRancher
	var downstreamReady, upstreamReady *readyMonitor

	fx := setUpImportedClusterWithHook(t, cs, "test-imported-mcm-disabled",
		[]cluster.ImportedNodePool{{ETCD: true, ControlPlane: true, Worker: true, Quantity: 1}},
		defaults.SomeK8sVersion,
		func(fx *importedClusterFixture) {
			downstream = newDownstreamRancher(t, ctx, fx, distro)

			endPhase := phase(t, "downstream-rancher/copy")
			downstream.copyBinary(t, hostBinary)
			endPhase()

			downstream.labelNodesAsHarvester(t)

			endPhase = phase(t, "downstream-rancher/start")
			downstream.start(t)
			downstreamReady = watchClusterReady(ctx, "downstream local cluster", "local",
				func(opts metav1.ListOptions) (watch.Interface, error) {
					return downstream.dynamic.Resource(mgmtClusterGVR).Watch(ctx, opts)
				}, unstructuredToCluster, mcmOnlyConditions...)

			// Connected is set by the cluster connected checker, which summarizes Ready as it does, so waiting
			// for it means the summary has run with this feature set at least once.
			waitForCluster(t, downstreamReady, downstreamRancherStartTimeout, "Ready and Connected", func(c *v3.Cluster) bool {
				return v3.ClusterConditionReady.IsTrue(c) && v3.ClusterConditionConnected.IsTrue(c)
			})
			waitForCluster(t, downstreamReady, downstreamRancherStartTimeout, "detected as harvester", func(c *v3.Cluster) bool {
				return c.Status.Provider == "harvester" && c.Labels["provider.cattle.io"] == "harvester"
			})
			downstream.waitForRollout(t, "rancher-webhook")
			downstream.waitForRollout(t, "system-upgrade-controller")
			downstream.assertFeaturesDisabled(t)
			endPhase()

			upstreamReady = watchClusterReady(ctx, "upstream management cluster "+fx.mgmtCluster.Name, fx.mgmtCluster.Name,
				cs.Mgmt.Cluster().Watch, typedToCluster)
		},
	)

	// setUpImportedClusterWithHook has already waited for the upstream cluster to be Ready, so this only
	// waits for the watch to have caught up with it.
	waitForCluster(t, upstreamReady, time.Minute, "Ready", func(c *v3.Cluster) bool { return v3.ClusterConditionReady.IsTrue(c) })

	endPhase := phase(t, "soak/imported")
	holdReady(t, readySoakDuration, downstreamReady, upstreamReady)
	endPhase()

	endPhase = phase(t, "downstream-rancher/restart")
	downstream.logNodeCRD(t)
	downstream.restart(t)
	downstream.assertFeaturesDisabled(t)
	endPhase()

	endPhase = phase(t, "soak/restarted")
	holdReady(t, readySoakDuration, downstreamReady, upstreamReady)
	endPhase()

	downstream.assertNoCrashes(t)
	t.Logf("downstream local cluster and upstream cluster %s stayed Ready throughout", fx.mgmtCluster.Name)
}

// hostRancherBinary returns the absolute path of the rancher binary to run downstream, failing the test if
// it is missing. That is the repository's bin/rancher (go test runs in the package directory, four levels
// below the repository root), unless V2PROV_DOWNSTREAM_RANCHER_BINARY names another, such as one built
// from an earlier commit to check the test fails against it.
func hostRancherBinary(t *testing.T) string {
	t.Helper()

	path := os.Getenv("V2PROV_DOWNSTREAM_RANCHER_BINARY")
	if path == "" {
		path = filepath.Join("..", "..", "..", "..", "bin", "rancher")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("running %s as the downstream rancher", path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("this test runs the repository's rancher binary inside the imported cluster, but it is not available: %v (build it with ./scripts/build-server)", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("%s is not executable", path)
	}
	return path
}

// downstreamRancher is a Rancher running as a systemd service on the init node of an imported cluster,
// with the clients the test talks to the downstream cluster through.
type downstreamRancher struct {
	fx      *importedClusterFixture
	distro  string
	podName string
	dynamic dynamic.Interface
}

// newDownstreamRancher builds a client for the downstream cluster from the init node's kubeconfig,
// through a port forward to the init node's API server that lasts until ctx is done. The kubeconfig
// names the loopback address, which the distro's serving certificate covers, so only its port changes.
// It also registers a hook that prints the downstream Rancher's logs if the test fails.
func newDownstreamRancher(t *testing.T, ctx context.Context, fx *importedClusterFixture, distro string) *downstreamRancher {
	t.Helper()

	podName := fx.pods[0].Name
	kubeconfig, err := cluster.ExecOnPod(fx.cs, fx.ns.Name, podName, "cat", downstreamKubeconfigPath(distro))
	if err != nil {
		t.Fatalf("reading downstream kubeconfig: %v", err)
	}
	restConfig, err := clientcmd.RESTConfigFromKubeConfig([]byte(kubeconfig))
	if err != nil {
		t.Fatalf("parsing downstream kubeconfig: %v", err)
	}
	localPort, err := forwardPodPort(ctx, fx.cs, fx.ns.Name, podName, 6443)
	if err != nil {
		t.Fatalf("forwarding to the downstream API server: %v", err)
	}
	restConfig.Host = "https://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort))

	dyn, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		t.Fatal(err)
	}

	d := &downstreamRancher{
		fx:      fx,
		distro:  distro,
		podName: podName,
		dynamic: dyn,
	}

	// Registered after the node namespace exists, so it runs before the namespace is deleted.
	fx.cs.OnClose(func() {
		if !t.Failed() {
			return
		}
		logs, err := d.exec(context.Background(), fmt.Sprintf("journalctl -u %s --no-pager -n 500", downstreamRancherUnit))
		if err != nil {
			logs += fmt.Sprintf("\n(failed to read logs: %v)", err)
		}
		fmt.Printf("downstream rancher logs for %s:\n%s\n", fx.mgmtCluster.Name, logs)
	})

	return d
}

func downstreamKubeconfigPath(distro string) string {
	return fmt.Sprintf("/etc/rancher/%[1]s/%[1]s.yaml", distro)
}

func (d *downstreamRancher) exec(ctx context.Context, script string) (string, error) {
	return cluster.ExecOnPodContext(ctx, d.fx.cs, d.fx.ns.Name, d.podName, "sh", "-c", script)
}

// copyBinary streams the host's rancher binary at path onto the init node, and checks it arrived intact.
func (d *downstreamRancher) copyBinary(t *testing.T, path string) {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	hash := sha256.New()
	dir := filepath.Dir(downstreamRancherBinary)
	script := fmt.Sprintf("set -e\nmkdir -p %[1]s\ncat > %[2]s.tmp\nchmod 0755 %[2]s.tmp\nmv %[2]s.tmp %[2]s\nsha256sum %[2]s\n", dir, downstreamRancherBinary)
	out, err := execOnPodWithStdin(d.fx.cs.Ctx, d.fx.cs, d.fx.ns.Name, d.podName, io.TeeReader(f, hash), "sh", "-c", script)
	if err != nil {
		t.Fatalf("copying %s to %s on %s: %v", path, downstreamRancherBinary, d.podName, err)
	}

	want := hex.EncodeToString(hash.Sum(nil))
	if got, _, _ := strings.Cut(strings.TrimSpace(out), " "); got != want {
		t.Fatalf("copied rancher binary has sha256 %q, want %q", got, want)
	}
}

// execOnPodWithStdin is cluster.ExecOnPodContext with stdin streamed to the command. The command sees
// end of file once stdin is exhausted.
func execOnPodWithStdin(ctx context.Context, cs *clients.Clients, namespace, podName string, stdin io.Reader, cmd ...string) (string, error) {
	req := cs.K8s.CoreV1().RESTClient().Post().
		Resource("pods").
		Namespace(namespace).
		Name(podName).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Command: cmd,
			Stdin:   true,
			Stdout:  true,
			Stderr:  true,
		}, scheme.ParameterCodec)

	executor, err := remotecommand.NewSPDYExecutor(cs.RESTConfig, "POST", req.URL())
	if err != nil {
		return "", fmt.Errorf("failed to create executor: %w", err)
	}

	var stdout, stderr bytes.Buffer
	if err := executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: &stdout, Stderr: &stderr}); err != nil {
		return stdout.String(), fmt.Errorf("exec failed: %w: %s", err, stderr.String())
	}
	return stdout.String(), nil
}

// forwardPodPort forwards a local port to podPort on the pod until ctx is done, and returns the local
// port once the first forward is ready. A forward that drops is set up again on the same local port, so
// a client of it sees only the connections that were open at the time fail.
func forwardPodPort(ctx context.Context, cs *clients.Clients, namespace, podName string, podPort int) (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	localPort := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return 0, err
	}

	transport, upgrader, err := spdy.RoundTripperFor(cs.RESTConfig)
	if err != nil {
		return 0, err
	}
	forwardURL := cs.K8s.CoreV1().RESTClient().Post().
		Resource("pods").
		Namespace(namespace).
		Name(podName).
		SubResource("portforward").
		URL()

	forward := func(ready chan struct{}) error {
		stop := make(chan struct{})
		finished := make(chan struct{})
		defer close(finished)
		go func() {
			select {
			case <-ctx.Done():
			case <-finished:
			}
			close(stop)
		}()

		dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, forwardURL)
		fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{fmt.Sprintf("%d:%d", localPort, podPort)}, stop, ready, io.Discard, io.Discard)
		if err != nil {
			return err
		}
		return fw.ForwardPorts()
	}

	firstReady := make(chan struct{})
	firstErr := make(chan error, 1)
	go func() {
		err := forward(firstReady)
		firstErr <- err
		for ctx.Err() == nil {
			logrus.Debugf("port forward to %s/%s:%d ended, restarting: %v", namespace, podName, podPort, err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			err = forward(make(chan struct{}))
		}
	}()

	select {
	case <-firstReady:
		return localPort, nil
	case err := <-firstErr:
		return 0, fmt.Errorf("port forward to %s/%s:%d: %w", namespace, podName, podPort, err)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// start installs and starts the downstream Rancher's systemd unit.
func (d *downstreamRancher) start(t *testing.T) {
	t.Helper()

	distroService := "k3s"
	if d.distro == capr.RuntimeRKE2 {
		distroService = "rke2-server"
	}

	env := []string{
		"KUBECONFIG=" + downstreamKubeconfigPath(d.distro),
		"CATTLE_FEATURES=" + mcmDisabledFeatures,
		"CATTLE_DEV_MODE=yes",
		"CATTLE_BOOTSTRAP_PASSWORD=admin",
	}
	// Install the same charts the upstream Rancher does.
	for _, key := range []string{"CATTLE_CHART_DEFAULT_URL", "CATTLE_CHART_DEFAULT_BRANCH", "CATTLE_RKE2_CHART_DEFAULT_BRANCH", "CATTLE_KDM_BRANCH"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}

	var unit strings.Builder
	fmt.Fprintf(&unit, "[Unit]\nDescription=Rancher with multi-cluster management disabled\nAfter=%[1]s.service\nWants=%[1]s.service\n\n[Service]\n", distroService)
	fmt.Fprintf(&unit, "WorkingDirectory=/var/lib/%s\n", downstreamRancherUnit)
	for _, e := range env {
		fmt.Fprintf(&unit, "Environment=%q\n", e)
	}
	fmt.Fprintf(&unit, "ExecStart=%s --https-listen-port=%d\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n",
		downstreamRancherBinary, downstreamRancherHTTPSPort)

	script := fmt.Sprintf("set -e\ntest -x %[1]s\nmkdir -p /var/lib/%[2]s\ncat > /etc/systemd/system/%[2]s.service <<'UNIT'\n%[3]sUNIT\nsystemctl daemon-reload\nsystemctl enable --now %[2]s\n",
		downstreamRancherBinary, downstreamRancherUnit, unit.String())
	if out, err := d.exec(d.fx.cs.Ctx, script); err != nil {
		t.Fatalf("starting downstream rancher: %v\noutput: %s", err, out)
	}
}

// labelNodesAsHarvester labels every downstream node as a Harvester node.
func (d *downstreamRancher) labelNodesAsHarvester(t *testing.T) {
	t.Helper()

	if out, err := d.fx.execKubectl(t, fmt.Sprintf("kubectl label nodes --all --overwrite %s=true", harvesterNodeLabel)); err != nil {
		t.Fatalf("labeling downstream nodes as harvester nodes: %v\noutput: %s", err, out)
	}
}

// waitForRollout waits for the downstream Rancher to have rolled out the cattle-system deployment name, one
// of the system charts it installs on start, so the cluster is imported into a fully installed Rancher, as
// a Harvester cluster is. Neither deployment exists until its chart is installed, so the wait covers that.
func (d *downstreamRancher) waitForRollout(t *testing.T, name string) {
	t.Helper()

	var lastOut string
	err := utilwait.PollUntilContextTimeout(d.fx.cs.Ctx, 5*time.Second, downstreamRancherStartTimeout, true, func(ctx context.Context) (bool, error) {
		out, err := d.fx.execKubectlContext(ctx, fmt.Sprintf("kubectl -n cattle-system rollout status deploy/%s --timeout=30s", name))
		lastOut = out
		if err != nil {
			lastOut = fmt.Sprintf("%s: %v", out, err)
		}
		return err == nil, nil
	})
	if err != nil {
		apps, _ := d.fx.execKubectl(t, "kubectl -n cattle-system get apps.catalog.cattle.io -o name")
		t.Fatalf("downstream rancher did not roll out %s: %v (last output: %s; apps in cattle-system: %s)", name, err, lastOut, strings.TrimSpace(apps))
	}
}

// assertFeaturesDisabled fails the test unless every feature in mcmDisabledFeatures that the downstream
// Rancher persists as a Feature object is in effect disabled. Features Rancher does not install (such as
// multi-cluster-management-agent) only exist in memory and are skipped, but multi-cluster-management
// must be present.
func (d *downstreamRancher) assertFeaturesDisabled(t *testing.T) {
	t.Helper()

	for _, entry := range strings.Split(mcmDisabledFeatures, ",") {
		name, _, _ := strings.Cut(entry, "=")
		obj, err := d.dynamic.Resource(mgmtFeatureGVR).Get(d.fx.cs.Ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) && name != "multi-cluster-management" {
			t.Logf("downstream feature %s is not persisted, skipping", name)
			continue
		} else if err != nil {
			t.Fatalf("getting downstream feature %s: %v", name, err)
		}

		var feature v3.Feature
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &feature); err != nil {
			t.Fatalf("converting downstream feature %s: %v", name, err)
		}

		enabled := feature.Status.Default
		if feature.Spec.Value != nil {
			enabled = *feature.Spec.Value
		}
		if feature.Status.LockedValue != nil {
			enabled = *feature.Status.LockedValue
		}
		if enabled {
			t.Errorf("downstream feature %s is enabled (spec.value=%v, status.default=%v, status.lockedValue=%v), want disabled",
				name, ptrString(feature.Spec.Value), feature.Status.Default, ptrString(feature.Status.LockedValue))
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func ptrString(b *bool) string {
	if b == nil {
		return "<nil>"
	}
	return fmt.Sprint(*b)
}

// logNodeCRD logs whether the downstream cluster has the nodes.management.cattle.io CRD, which only MCM
// installs, and whose presence the startup migration Rancher used to run took as a sign to enable MCM.
func (d *downstreamRancher) logNodeCRD(t *testing.T) {
	t.Helper()

	_, err := d.fx.execKubectl(t, "kubectl get crd nodes.management.cattle.io")
	t.Logf("downstream cluster has nodes.management.cattle.io CRD: %v", err == nil)
}

// restart restarts the downstream Rancher and waits for the new process to serve /healthz.
func (d *downstreamRancher) restart(t *testing.T) {
	t.Helper()

	mainPID := func(ctx context.Context) (string, error) {
		out, err := d.exec(ctx, fmt.Sprintf("systemctl show -p MainPID --value %s", downstreamRancherUnit))
		return strings.TrimSpace(out), err
	}

	before, err := mainPID(d.fx.cs.Ctx)
	if err != nil {
		t.Fatalf("getting downstream rancher pid: %v", err)
	}
	if out, err := d.exec(d.fx.cs.Ctx, "systemctl restart "+downstreamRancherUnit); err != nil {
		t.Fatalf("restarting downstream rancher: %v\noutput: %s", err, out)
	}

	var last string
	err = utilwait.PollUntilContextTimeout(d.fx.cs.Ctx, 5*time.Second, downstreamRancherStartTimeout, true, func(ctx context.Context) (bool, error) {
		pid, err := mainPID(ctx)
		if err != nil || pid == "0" || pid == before {
			last = fmt.Sprintf("pid %q (was %q), err %v", pid, before, err)
			return false, nil
		}
		out, err := d.exec(ctx, fmt.Sprintf("curl -skf https://127.0.0.1:%d/healthz", downstreamRancherHTTPSPort))
		last = fmt.Sprintf("pid %s, healthz %q, err %v", pid, out, err)
		return err == nil, nil
	})
	if err != nil {
		t.Fatalf("downstream rancher did not come back after restart: %v (last: %s)", err, last)
	}
}

// assertNoCrashes fails the test if systemd had to restart the downstream Rancher. Restart=always would
// otherwise hide a crash, since the Ready conditions persist in the cluster while Rancher is down.
func (d *downstreamRancher) assertNoCrashes(t *testing.T) {
	t.Helper()

	out, err := d.exec(d.fx.cs.Ctx, fmt.Sprintf("systemctl show -p NRestarts --value %s", downstreamRancherUnit))
	if err != nil {
		t.Fatalf("getting downstream rancher restart count: %v", err)
	}
	if restarts := strings.TrimSpace(out); restarts != "0" {
		t.Fatalf("downstream rancher exited unexpectedly and was restarted by systemd %s time(s)", restarts)
	}
}

// readyMonitor records every state a management cluster's Ready condition passes through, from a watch
// that runs until its context is done. It never touches the test itself, so it can outlive it.
type readyMonitor struct {
	description string
	forbidden   []string

	mu         sync.Mutex
	latest     *v3.Cluster
	everReady  bool
	violations []string
}

// watchClusterReady starts watching the management cluster name through watchFn, converting each object
// it sees with toCluster. Once the cluster has been Ready, any update in which it is not is recorded as
// a violation, as is any update that carries one of the forbidden conditions, whatever Ready is. The
// watch resumes from the last resource version it saw when it closes, so no update is missed unless the
// resource version expires, in which case it relists.
func watchClusterReady(ctx context.Context, description, name string, watchFn func(metav1.ListOptions) (watch.Interface, error), toCluster func(runtime.Object) (*v3.Cluster, error), forbidden ...string) *readyMonitor {
	m := &readyMonitor{description: description, forbidden: forbidden}

	go func() {
		resourceVersion := ""
		for ctx.Err() == nil {
			w, err := watchFn(metav1.ListOptions{
				FieldSelector:   "metadata.name=" + name,
				ResourceVersion: resourceVersion,
			})
			if err != nil {
				logrus.Debugf("[%s] watch failed, retrying: %v", description, err)
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
				}
				continue
			}
			resourceVersion = m.consume(ctx, w, resourceVersion, toCluster)
		}
	}()

	return m
}

// consume records the events from w until it closes or ctx is done, and returns the resource version to
// resume from.
func (m *readyMonitor) consume(ctx context.Context, w watch.Interface, resourceVersion string, toCluster func(runtime.Object) (*v3.Cluster, error)) string {
	defer w.Stop()

	for {
		select {
		case <-ctx.Done():
			return resourceVersion
		case event, open := <-w.ResultChan():
			if !open {
				return resourceVersion
			}
			switch event.Type {
			case watch.Error:
				err := apierrors.FromObject(event.Object)
				logrus.Debugf("[%s] watch error, restarting: %v", m.description, err)
				if apierrors.IsResourceExpired(err) || apierrors.IsGone(err) {
					return ""
				}
				return resourceVersion
			case watch.Added, watch.Modified:
				c, err := toCluster(event.Object)
				if err != nil {
					logrus.Errorf("[%s] %v", m.description, err)
					continue
				}
				resourceVersion = c.ResourceVersion
				m.observe(c)
			case watch.Deleted:
				m.mu.Lock()
				if m.everReady {
					m.violations = append(m.violations, fmt.Sprintf("%s was deleted at %s", m.description, time.Now().UTC().Format(time.RFC3339)))
				}
				m.latest = nil
				m.mu.Unlock()
			}
		}
	}
}

func (m *readyMonitor) observe(c *v3.Cluster) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.latest = c
	for _, cond := range c.Status.Conditions {
		if slices.Contains(m.forbidden, string(cond.Type)) {
			m.violations = append(m.violations, fmt.Sprintf("%s has condition %s=%s (reason %q, message %q) at resourceVersion %s, which nothing resolves with MCM disabled; conditions: %s",
				m.description, cond.Type, cond.Status, cond.Reason, cond.Message, c.ResourceVersion, summarizeConditions(c)))
		}
	}
	ready := v3.ClusterConditionReady.IsTrue(c)
	logrus.Debugf("[%s] resourceVersion %s Ready=%q", m.description, c.ResourceVersion, v3.ClusterConditionReady.GetStatus(c))
	if ready {
		m.everReady = true
		return
	}
	if m.everReady {
		m.violations = append(m.violations, fmt.Sprintf("%s stopped being Ready at %s (resourceVersion %s): status %q, reason %q, message %q; conditions: %s",
			m.description, time.Now().UTC().Format(time.RFC3339), c.ResourceVersion,
			v3.ClusterConditionReady.GetStatus(c), v3.ClusterConditionReady.GetReason(c), v3.ClusterConditionReady.GetMessage(c),
			summarizeConditions(c)))
	}
}

func summarizeConditions(c *v3.Cluster) string {
	parts := make([]string, 0, len(c.Status.Conditions))
	for _, cond := range c.Status.Conditions {
		parts = append(parts, fmt.Sprintf("%s=%s", cond.Type, cond.Status))
	}
	return strings.Join(parts, ", ")
}

func (m *readyMonitor) snapshot() (*v3.Cluster, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.latest, append([]string(nil), m.violations...)
}

// waitForCluster waits for the latest state m has seen to satisfy cond, failing early on a violation.
func waitForCluster(t *testing.T, m *readyMonitor, timeout time.Duration, what string, cond func(*v3.Cluster) bool) {
	t.Helper()

	err := utilwait.PollUntilContextTimeout(context.Background(), 2*time.Second, timeout, true, func(context.Context) (bool, error) {
		latest, violations := m.snapshot()
		if len(violations) > 0 {
			return false, errors.New(strings.Join(violations, "\n"))
		}
		return latest != nil && cond(latest), nil
	})
	if err != nil {
		latest, _ := m.snapshot()
		state := "never observed"
		if latest != nil {
			state = summarizeConditions(latest)
		}
		t.Fatalf("waiting for %s to be %s: %v (latest conditions: %s)", m.description, what, err, state)
	}
}

// holdReady waits for d, failing as soon as any monitor records a violation, then checks each is Ready.
func holdReady(t *testing.T, d time.Duration, monitors ...*readyMonitor) {
	t.Helper()

	check := func() {
		t.Helper()
		var all []string
		for _, m := range monitors {
			_, violations := m.snapshot()
			all = append(all, violations...)
		}
		if len(all) > 0 {
			t.Fatalf("Ready did not hold:\n%s", strings.Join(all, "\n"))
		}
	}

	deadline := time.After(d)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for done := false; !done; {
		select {
		case <-deadline:
			done = true
		case <-ticker.C:
			check()
		}
	}
	check()

	for _, m := range monitors {
		latest, _ := m.snapshot()
		if latest == nil || !v3.ClusterConditionReady.IsTrue(latest) {
			t.Fatalf("%s is not Ready after holding for %s", m.description, d)
		}
	}
}

func typedToCluster(obj runtime.Object) (*v3.Cluster, error) {
	c, ok := obj.(*v3.Cluster)
	if !ok {
		return nil, fmt.Errorf("unexpected object %T in cluster watch", obj)
	}
	return c, nil
}

func unstructuredToCluster(obj runtime.Object) (*v3.Cluster, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil, fmt.Errorf("unexpected object %T in cluster watch", obj)
	}
	var c v3.Cluster
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &c); err != nil {
		return nil, fmt.Errorf("converting cluster %s: %w", u.GetName(), err)
	}
	return &c, nil
}
