module github.com/rancher/rancher/pkg/apis

go 1.27.5

replace (
	github.com/rancher/aks-operator => github.com/rancher-teja/aks-operator v1.13.0-rc.1.0.20261222113345-3f2ddf68662a
	github.com/rancher/ali-operator => github.com/rancher-teja/ali-operator v1.13.0-rc.1.0.20261222114859-239931c51daf
	github.com/rancher/eks-operator => github.com/rancher-teja/eks-operator v1.15.0-rc.1.0.20261222114507-04ad2d92b04c
	github.com/rancher/gke-operator => github.com/rancher-teja/gke-operator v1.15.0-rc.1.0.20261222114443-d25930dfa5a9
	github.com/rancher/lasso => github.com/rancher-teja/lasso v0.2.9-0.20261222045753-b60921826b46
	github.com/rancher/norman => github.com/rancher-teja/norman v0.9.3-0.20261222054806-698b00a2e5e4
	github.com/rancher/rancher/pkg/plan => ../plan
	github.com/rancher/wrangler/v3 => github.com/rancher-teja/wrangler/v3 v3.6.0-rc.1.0.20261222074847-1b329109587a

	k8s.io/api => k8s.io/api v0.38.0
	k8s.io/apiextensions-apiserver => k8s.io/apiextensions-apiserver v0.38.0
	k8s.io/apimachinery => k8s.io/apimachinery v0.38.0
	k8s.io/apiserver => k8s.io/apiserver v0.38.0
	k8s.io/cli-runtime => k8s.io/cli-runtime v0.38.0
	k8s.io/client-go => k8s.io/client-go v0.38.0
	k8s.io/cloud-provider => k8s.io/cloud-provider v0.38.0
	k8s.io/component-base => k8s.io/component-base v0.38.0
	k8s.io/component-helpers => k8s.io/component-helpers v0.38.0
	k8s.io/controller-manager => k8s.io/controller-manager v0.38.0
	k8s.io/cri-api => k8s.io/cri-api v0.38.0
	k8s.io/cri-client => k8s.io/cri-client v0.38.0
	k8s.io/csi-translation-lib => k8s.io/csi-translation-lib v0.38.0
	k8s.io/dynamic-resource-allocation => k8s.io/dynamic-resource-allocation v0.38.0
	k8s.io/endpointslice => k8s.io/endpointslice v0.38.0
	k8s.io/externaljwt => k8s.io/externaljwt v0.38.0
	k8s.io/kube-controller-manager => k8s.io/kube-controller-manager v0.38.0
	k8s.io/kube-proxy => k8s.io/kube-proxy v0.38.0
	k8s.io/kube-scheduler => k8s.io/kube-scheduler v0.38.0
	k8s.io/kubectl => k8s.io/kubectl v0.38.0
	k8s.io/kubelet => k8s.io/kubelet v0.38.0
	k8s.io/kubernetes => k8s.io/kubernetes v1.38.0
	k8s.io/legacy-cloud-providers => k8s.io/legacy-cloud-providers v0.38.0
	k8s.io/metrics => k8s.io/metrics v0.38.0
	k8s.io/mount-utils => k8s.io/mount-utils v0.38.0
	k8s.io/pod-security-admission => k8s.io/pod-security-admission v0.38.0
	k8s.io/sample-apiserver => k8s.io/sample-apiserver v0.38.0
)

require (
	github.com/rancher/aks-operator v1.16.0
	github.com/rancher/ali-operator v1.16.0
	github.com/rancher/eks-operator v1.16.0
	github.com/rancher/fleet/pkg/apis v0.17.0-rc.1
	github.com/rancher/gke-operator v1.16.0
	github.com/rancher/norman v0.11.1
	github.com/rancher/rancher/pkg/plan v0.0.0-20260828234415-cde38be6980a
	github.com/rancher/wrangler/v3 v3.8.1
	github.com/sirupsen/logrus v1.10.2
	github.com/stretchr/testify v1.12.1
	k8s.io/api v0.38.0
	k8s.io/apimachinery v0.38.0
	sigs.k8s.io/cluster-api/api v1.14.4
)

require (
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/davecgh/go-spew v1.1.2-0.20180830191138-d8f796af33cc // indirect
	github.com/evanphx/json-patch v5.9.11+incompatible // indirect
	github.com/fxamacker/cbor/v2 v2.9.4 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-openapi/jsonpointer v1.0.2 // indirect
	github.com/go-openapi/jsonreference v1.0.2 // indirect
	github.com/go-openapi/swag/conv v0.29.2 // indirect
	github.com/go-openapi/swag/jsonutils v0.29.2 // indirect
	github.com/go-openapi/swag/pools v0.29.2 // indirect
	github.com/go-openapi/swag/typeutils v0.29.2 // indirect
	github.com/google/gnostic-models v0.7.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.73.1 // indirect
	github.com/prometheus/procfs v0.22.0 // indirect
	github.com/rancher/lasso v0.2.10 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	go.yaml.in/yaml/v2 v2.4.4 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/evanphx/json-patch.v4 v4.13.0 // indirect
	gopkg.in/inf.v0 v0.9.1 // indirect
	k8s.io/apiextensions-api v0.38.0 // indirect
	k8s.io/apiextensions-apiserver v0.38.0 // indirect
	k8s.io/client-go v12.0.0+incompatible // indirect
	k8s.io/klog/v2 v2.140.0 // indirect
	k8s.io/kube-openapi v0.0.0-20261014044854-ca3452a79603 // indirect
	k8s.io/utils v0.0.0-20261209134722-0fdc4ec4e9cd // indirect
	sigs.k8s.io/json v0.0.0-20250730193827-2d320260d730 // indirect
	sigs.k8s.io/randfill v1.0.0 // indirect
	sigs.k8s.io/structured-merge-diff/v7 v7.0.1 // indirect
	sigs.k8s.io/yaml v1.6.0 // indirect
)
