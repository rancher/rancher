ARG ARCH=amd64

ARG BUILD_WORKDIR=/app

ARG GODEP_APISERVER=scratch
ARG GODEP_APISERVER_PATH
ARG GODEP_LASSO=scratch
ARG GODEP_LASSO_PATH
ARG GODEP_NORMAN=scratch
ARG GODEP_NORMAN_PATH
ARG GODEP_REMOTEDIALER=scratch
ARG GODEP_REMOTEDIALER_PATH
ARG GODEP_SHEPHERD=scratch
ARG GODEP_SHEPHERD_PATH
ARG GODEP_STEVE=scratch
ARG GODEP_STEVE_PATH
ARG GODEP_WRANGLER=scratch
ARG GODEP_WRANGLER_PATH

ARG CHART_DEFAULT_BRANCH=dev-v2.16
ARG PARTNER_CHART_DEFAULT_BRANCH=main
ARG RKE2_CHART_DEFAULT_BRANCH=main
# kontainer-driver-metadata branch to be set for specific branch other than dev/master, logic at rancher/rancher/pkg/settings/setting.go
ARG CATTLE_KDM_BRANCH=dev-v2.17
ARG VERSION=${VERSION}

FROM --platform=$BUILDPLATFORM ${GODEP_APISERVER} AS godep-apiserver
FROM --platform=$BUILDPLATFORM ${GODEP_LASSO} AS godep-lasso
FROM --platform=$BUILDPLATFORM ${GODEP_NORMAN} AS godep-norman
FROM --platform=$BUILDPLATFORM ${GODEP_REMOTEDIALER} AS godep-remotedialer
FROM --platform=$BUILDPLATFORM ${GODEP_SHEPHERD} AS godep-shepherd
FROM --platform=$BUILDPLATFORM ${GODEP_STEVE} AS godep-steve
FROM --platform=$BUILDPLATFORM ${GODEP_WRANGLER} AS godep-wrangler

FROM registry.suse.com/bci/bci-nano:16.0 AS final
FROM registry.suse.com/bci/bci-base:16.0 AS base-builder

# Extend bci-nano base image by creating a chroot
FROM base-builder AS chroot-builder
# Install system packages using builder image that has zypper
COPY --from=final / /chroot/

# Assert that builder matches the target OS version
RUN [ "$(grep '^VERSION=' /etc/os-release)" = "$(grep '^VERSION=' /chroot/etc/os-release)" ]

# Packages used in both images
RUN zypper refresh && \
    # Early install coreutils-single (smaller size), otherwise coreutils will be transitively installed
    # `coreutils-single` installs `tail` (among other tools), which is needed by the audit-log sidecar container
    zypper --installroot /chroot -n in --no-recommends coreutils-single && \
    zypper --installroot /chroot -n in --no-recommends \
      catatonit curl util-linux ca-certificates findutils xz gzip tar gawk vim-small \
      ca-certificates-mozilla `# the -prebuilt package in the base image is not sufficient, as we are running update-ca-certificates in the entrypoint` && \
    zypper ar -f https://rpm.rancher.io/pkgs/prime pkgs && \
    rpm --root /chroot --import https://raw.githubusercontent.com/rancher/rancher/refs/heads/main/rancher-rpm-pkgs.key && \
    zypper --installroot /chroot -n in -r pkgs kubectl-1.37

# The symbolic link target has no /chroot prefix.
# TODO: remove `kubectl` usage from Go code
RUN ln -s /usr/bin/kubectl-1.37 /chroot/usr/bin/kubectl


FROM chroot-builder AS chroot-builder-server
RUN zypper --installroot /chroot -n in --no-recommends \
      unzip sed shadow netcat-openbsd mkisofs && \
    zypper --installroot /chroot clean -a && \
    rm -rf /chroot/var/cache/zypp/* /chroot/var/log/zypp/* /chroot/tmp/* /chroot/var/tmp/* /chroot/usr/share/doc/packages/*


FROM chroot-builder AS chroot-builder-agent
RUN zypper --installroot /chroot -n in --no-recommends \
      sed grep jq hostname iproute2 less bash-completion bind-utils acl sysstat && \
    zypper --installroot /chroot clean -a && \
    rm -rf /chroot/var/cache/zypp/* /chroot/var/log/zypp/* /chroot/tmp/* /chroot/var/tmp/* /chroot/usr/share/doc/packages/*


FROM --platform=$BUILDPLATFORM registry.suse.com/rancher/appco-go:1.27.5 AS go-builder
ARG CGO_ENABLED=0
ENV CGO_ENABLED=$CGO_ENABLED
ENV GOMODCACHE=/root/.cache/go/modcache
ENV GOCACHE=/root/.cache/go/cache

FROM base-builder AS downloads
ARG CATTLE_KDM_BRANCH
RUN mkdir -p /var/lib/rancher-data/driver-metadata && \
    curl -sLf "https://releases.rancher.com/kontainer-driver-metadata/${CATTLE_KDM_BRANCH}/data.json" > /var/lib/rancher-data/driver-metadata/data.json


# Enable exporting of the k3s images as part of the build process.
FROM --platform=$BUILDPLATFORM go-builder AS images
ARG TARGETARCH
WORKDIR /src
ENV CATTLE_K3S_VERSION=v1.37.4+k3s1
COPY hack/airgap/go.mod hack/airgap/go.sum /src/
RUN --mount=type=cache,target=/root/.cache,id=rancher go mod download
COPY hack/airgap/ /src/
RUN --mount=type=cache,target=/root/.cache,id=rancher go build -o export-images ./...
RUN ./export-images -arch ${TARGETARCH} -k3s-version ${CATTLE_K3S_VERSION} -output /src/k3s-airgap-images.tar

# Output just k3s images
FROM scratch AS k3s-images
COPY --from=images /src/k3s-airgap-images.tar /k3s-airgap-images.tar

# Download system charts for embedding
FROM --platform=$BUILDPLATFORM go-builder AS systemcharts
ARG TARGETARCH
WORKDIR /src
COPY hack/systemcharts/* build.yaml /src/
RUN --mount=type=cache,target=/root/.cache,id=rancher go run ./main.go --build-yaml build.yaml --output-dir /systemcharts

# rancher-deps is the base of the stages that build Go binaries from this repository (rancher-build, webhook-build). It
# has the local replace directives of dependencies (godep-*) and the downloaded go mod dependencies, loaded early to
# optimize caching.
FROM --platform=$BUILDPLATFORM go-builder AS rancher-deps
ARG BUILD_WORKDIR
WORKDIR ${BUILD_WORKDIR}
ARG GODEP_APISERVER_PATH
COPY --from=godep-apiserver / ${GODEP_APISERVER_PATH}
ARG GODEP_LASSO_PATH
COPY --from=godep-lasso / ${GODEP_LASSO_PATH}
ARG GODEP_NORMAN_PATH
COPY --from=godep-norman / ${GODEP_NORMAN_PATH}
ARG GODEP_REMOTEDIALER_PATH
COPY --from=godep-remotedialer / ${GODEP_REMOTEDIALER_PATH}
ARG GODEP_SHEPHERD_PATH
COPY --from=godep-shepherd / ${GODEP_SHEPHERD_PATH}
ARG GODEP_STEVE_PATH
COPY --from=godep-steve / ${GODEP_STEVE_PATH}
ARG GODEP_WRANGLER_PATH
COPY --from=godep-wrangler / ${GODEP_WRANGLER_PATH}
# Only invalidate cache if go.mod/go.sum changes.
COPY go.mod go.sum ./
COPY pkg/apis/go.mod pkg/apis/go.sum pkg/apis/
COPY pkg/client/go.mod pkg/client/go.sum pkg/client/
COPY pkg/plan/go.mod pkg/plan/go.sum pkg/plan/
RUN --mount=type=cache,target=/root/.cache,id=rancher go mod download
RUN --mount=type=cache,target=/root/.cache,id=rancher cd pkg/apis && go mod download
RUN --mount=type=cache,target=/root/.cache,id=rancher cd pkg/client && go mod download

# rancher-build is an intermediate target to build Rancher's go binaries.
FROM rancher-deps AS rancher-build
ARG VERSION
ARG COMMIT
ARG TAGS="embedded_systemcharts"
ARG LINKFLAGS="-extldflags -static -s"
ARG GCFLAGS
ARG TARGETOS
ARG TARGETARCH
COPY cmd/ cmd/
COPY internal/ internal/
COPY pkg/ pkg/
COPY main.go ./
COPY --from=systemcharts /systemcharts/*.tgz pkg/catalogv2/system/embedded/
RUN --mount=type=cache,target=/root/.cache,id=rancher GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags "${TAGS}" -ldflags "-X github.com/rancher/rancher/pkg/version.Version=${VERSION} -X github.com/rancher/rancher/pkg/version.GitCommit=${COMMIT} ${LINKFLAGS}" ${GCFLAGS:+-gcflags "$GCFLAGS"} -o /app/rancher
RUN --mount=type=cache,target=/root/.cache,id=rancher GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags "${TAGS}" -ldflags "-X main.VERSION=${VERSION} -X github.com/rancher/rancher/pkg/version.Version=${VERSION} -X github.com/rancher/rancher/pkg/version.GitCommit=${COMMIT} ${LINKFLAGS}" ${GCFLAGS:+-gcflags "$GCFLAGS"} -o /app/agent ./cmd/agent

# webhook-build builds the rancher-webhook binary. It is its own stage so that building the server does not build it, and
# the other way around. Like rancher-build, it supports local replace directives of dependencies.
FROM rancher-deps AS webhook-build
ARG VERSION
ARG COMMIT
ARG LINKFLAGS="-extldflags -static -s"
ARG GCFLAGS
ARG TARGETOS
ARG TARGETARCH
COPY cmd/ cmd/
COPY internal/ internal/
COPY pkg/ pkg/
RUN --mount=type=cache,target=/root/.cache,id=rancher CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags "-X main.Version=${VERSION} -X main.GitCommit=${COMMIT} ${LINKFLAGS}" ${GCFLAGS:+-gcflags "$GCFLAGS"} -o /app/webhook ./cmd/webhook

# Output just the server binary
FROM scratch AS server-binary
COPY --from=rancher-build /app/rancher /bin/rancher


# Final server target, extract the bci-nano chroot we prepared
FROM scratch AS server
COPY --from=chroot-builder-server /chroot/ /

# Explicitly set PATH, replicating the original BCI Nano base config, lost by using `FROM scratch`
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# Test that some of the dependency binaries were copied
# and are working on the target image.
RUN /usr/bin/unshare --version && \
    /usr/bin/mount --version && \
    /usr/bin/umount --version && \
    /usr/bin/nsenter --version

# pkg/jailer expects /etc/nsswitch.conf; SLES 16 only ships it under /usr/etc.
RUN cp /usr/etc/nsswitch.conf /etc/nsswitch.conf

RUN useradd rancher && \
    groupadd jail-accessors && \
    usermod -aG jail-accessors rancher && \
    mkdir -p /var/lib/rancher /var/lib/cattle /opt/jail /opt/drivers/management-state/bin && \
    chgrp jail-accessors /var/lib/rancher /var/lib/cattle /usr/local/bin && \
    chmod 750            /var/lib/rancher /var/lib/cattle /usr/local/bin && \
    chmod g+s            /var/lib/rancher /var/lib/cattle /usr/local/bin
RUN ln -s /usr/bin/rancher /usr/bin/reset-password && \
    ln -s /usr/bin/rancher /usr/bin/ensure-default-admin
WORKDIR /var/lib/rancher

ARG ARCH
ARG IMAGE_REPO=rancher
ARG IMAGE_NAME=rancher-server
ARG CHART_DEFAULT_BRANCH
ARG PARTNER_CHART_DEFAULT_BRANCH
ARG RKE2_CHART_DEFAULT_BRANCH
ARG CATTLE_KDM_BRANCH

ENV CATTLE_CHART_DEFAULT_BRANCH=$CHART_DEFAULT_BRANCH
ENV CATTLE_PARTNER_CHART_DEFAULT_BRANCH=$PARTNER_CHART_DEFAULT_BRANCH
ENV CATTLE_RKE2_CHART_DEFAULT_BRANCH=$RKE2_CHART_DEFAULT_BRANCH
# Managed by go generate from build.yaml (machineProvisionImage); do not edit.
# The CATTLE_MACHINE_CHECKSUM_* lines are NOT generated: updatecli refreshes them on bumps; edit by hand otherwise.
ENV CATTLE_MACHINE_VERSION=v0.15.0-rancher147-rc.1
ENV CATTLE_MACHINE_CHECKSUM_amd64=0ef4f4d2b2ffa9119eec2052f8575b3a7d186da8a70c8db74f0a8d6342916e04
ENV CATTLE_MACHINE_CHECKSUM_arm64=77a10eec9dfe0ebb1e95f5d5543c20dd4134039f9591f56b9a35ea3bc301d1b3
ENV CATTLE_K3S_VERSION=v1.37.4+k3s1
ENV CATTLE_MACHINE_PROVISION_IMAGE=rancher/machine:${CATTLE_MACHINE_VERSION}
# For displaying Helm version in the UI only.
ENV CATTLE_HELM_VERSION=v4.3.1
# make sure the version number is consistent with the one at Line 100 of pkg/data/management/machinedriver_data.go
ENV DOCKER_MACHINE_HARVESTER_VERSION=v1.1.4
ENV DOCKER_MACHINE_HARVESTER_CHECKSUM_amd64=372c4d9796c65ee2e8ff07745aad6aa65528bcca8f47f83877cc9e9e83537526
ENV DOCKER_MACHINE_HARVESTER_CHECKSUM_arm64=e6eb7d86bed45a8e6f9261ed4bc533457764fecf1c03353ac2611e875a3ac8a6
ENV CATTLE_KDM_BRANCH=${CATTLE_KDM_BRANCH}
# Managed by go generate from build.yaml (winsAgentVersion); do not edit.
# The CATTLE_WINS_AGENT_CHECKSUM* lines are NOT generated: updatecli refreshes them on bumps; edit by hand otherwise.
ENV CATTLE_WINS_AGENT_VERSION=v0.16.1
ENV CATTLE_WINS_AGENT_CHECKSUM=b887192aceaaa46d5bf675f71c981e2ab00bcb0d6675d1a1b9160a8a09e3f774
ENV CATTLE_WINS_AGENT_CHECKSUM_install=551ab55e30f0fad203bedbee819662e198ba567f76cd0d31f71fc07dc309d45a
ENV CATTLE_WINS_AGENT_CHECKSUM_uninstall=af543484cfd5c72556dedc677569e3eec5c537b011f9c96ca8974be6090869f7
ENV CATTLE_WINS_AGENT_INSTALL_SCRIPT=https://raw.githubusercontent.com/rancher/wins/${CATTLE_WINS_AGENT_VERSION}/install.ps1
ENV CATTLE_WINS_AGENT_UNINSTALL_SCRIPT=https://raw.githubusercontent.com/rancher/wins/${CATTLE_WINS_AGENT_VERSION}/uninstall.ps1
ENV CATTLE_WINS_AGENT_UPGRADE_IMAGE=rancher/wins:${CATTLE_WINS_AGENT_VERSION}
ENV CATTLE_CSI_PROXY_AGENT_VERSION=v1.1.3
ENV CATTLE_CSI_PROXY_AGENT_CHECKSUM=e87a56f9317b73a6cce98a071b8482f27eae07e8bbd3932ab33cb00b13693b73
# make sure the CATTLE_SYSTEM_AGENT_VERSION is consistent with tests/v2/codecoverage/package/Dockerfile
# Managed by go generate from build.yaml (systemAgentVersion); do not edit.
# The CATTLE_SYSTEM_AGENT_CHECKSUM_* lines are NOT generated: updatecli refreshes them on bumps; edit by hand otherwise.
ENV CATTLE_SYSTEM_AGENT_VERSION=v0.17.0-rc.2
ENV CATTLE_SYSTEM_AGENT_CHECKSUM_amd64=16a5edd8138f8eec02a618a4eb033130d8c5653a470c3a27faa87c40901c7150
ENV CATTLE_SYSTEM_AGENT_CHECKSUM_arm64=092a98a34e69c5a88df3aec01d0b1a690bb3ade99bc3a85ab1f1200327c9e2da
ENV CATTLE_SYSTEM_AGENT_CHECKSUM_install=6b882578730af52b16b1686651b25d390e07f359d457c543a393fb2a15db5e2f
ENV CATTLE_SYSTEM_AGENT_CHECKSUM_uninstall=d25788dd77df198adcfa954f04cc6de6c9bf4c4247e03a9e2e5578a478ba51e3
ENV CATTLE_SYSTEM_AGENT_DOWNLOAD_PREFIX=https://github.com/rancher/system-agent/releases/download
ENV CATTLE_SYSTEM_AGENT_UPGRADE_IMAGE=rancher/system-agent:${CATTLE_SYSTEM_AGENT_VERSION}-suc
ENV CATTLE_SYSTEM_AGENT_INSTALLER_IMAGE=rancher/system-agent-installer-
# make sure the ENV CATTLE_SYSTEM_AGENT_INSTALL_SCRIPT is consistent with pkg/settings/setting.go to utlize the local version of install script downloaded during build/package
ENV CATTLE_SYSTEM_AGENT_INSTALL_SCRIPT=${CATTLE_SYSTEM_AGENT_DOWNLOAD_PREFIX}/${CATTLE_SYSTEM_AGENT_VERSION}/install.sh
ENV CATTLE_SYSTEM_AGENT_UNINSTALL_SCRIPT=${CATTLE_SYSTEM_AGENT_DOWNLOAD_PREFIX}/${CATTLE_SYSTEM_AGENT_VERSION}/system-agent-uninstall.sh

# Managed by go generate from build.yaml (systemUpgradeControllerVersion); do not edit.
ENV CATTLE_SYSTEM_UPGRADE_CONTROLLER_CHART_VERSION=111.0.2

# AKS,EKS,GKE Operator charts versions
ARG CATTLE_AKS_OPERATOR_VERSION
ENV CATTLE_AKS_OPERATOR_VERSION=$CATTLE_AKS_OPERATOR_VERSION
ARG CATTLE_EKS_OPERATOR_VERSION
ENV CATTLE_EKS_OPERATOR_VERSION=$CATTLE_EKS_OPERATOR_VERSION
ARG CATTLE_GKE_OPERATOR_VERSION
ENV CATTLE_GKE_OPERATOR_VERSION=$CATTLE_GKE_OPERATOR_VERSION
ARG CATTLE_ALI_OPERATOR_VERSION
ENV CATTLE_ALI_OPERATOR_VERSION=$CATTLE_ALI_OPERATOR_VERSION


RUN case "${ARCH}" in \
        amd64) CATTLE_MACHINE_CHECKSUM="${CATTLE_MACHINE_CHECKSUM_amd64}" ;; \
        arm64) CATTLE_MACHINE_CHECKSUM="${CATTLE_MACHINE_CHECKSUM_arm64}" ;; \
        *) echo "Unsupported: ${ARCH}"; exit 1 ;; \
    esac && \
    curl -fsSL "https://github.com/rancher/machine/releases/download/${CATTLE_MACHINE_VERSION}/rancher-machine-${ARCH}.tar.gz"  > /tmp/rancher-machine.tar.gz && \
    printf "%s  %s\n" "${CATTLE_MACHINE_CHECKSUM}" "/tmp/rancher-machine.tar.gz" > machine.sha256 && \
    sha256sum -c machine.sha256 && \
    rm machine.sha256 && \
    tar xvzf /tmp/rancher-machine.tar.gz -C /usr/bin && \
    rm /tmp/rancher-machine.tar.gz && \
    chown root:root /usr/bin/rancher-machine

RUN case "${ARCH}" in \
        amd64) DOCKER_MACHINE_HARVESTER_CHECKSUM="${DOCKER_MACHINE_HARVESTER_CHECKSUM_amd64}" ;; \
        arm64) DOCKER_MACHINE_HARVESTER_CHECKSUM="${DOCKER_MACHINE_HARVESTER_CHECKSUM_arm64}" ;; \
        *) echo "Unsupported: ${ARCH}"; exit 1 ;; \
    esac && \
    curl -fsSL "https://github.com/harvester/docker-machine-driver-harvester/releases/download/${DOCKER_MACHINE_HARVESTER_VERSION}/docker-machine-driver-harvester-${ARCH}.tar.gz"  > /tmp/docker-machine-driver-harvester.tar.gz && \
    printf "%s  %s\n" "${DOCKER_MACHINE_HARVESTER_CHECKSUM}" "/tmp/docker-machine-driver-harvester.tar.gz" > machine-harvester.sha256 && \
    sha256sum -c machine-harvester.sha256 && \
    rm machine-harvester.sha256 && \
    tar xvzf /tmp/docker-machine-driver-harvester.tar.gz -C /opt/drivers/management-state/bin && \
    mkdir -p /usr/share/rancher/ui-dashboard/assets/ && \
    ln -s /opt/drivers/management-state/bin/docker-machine-driver-harvester /usr/share/rancher/ui-dashboard/assets/ && \
    rm /tmp/docker-machine-driver-harvester.tar.gz


ENV CATTLE_DASHBOARD_UI_VERSION=master

ENV CATTLE_CLI_VERSION=v2.15.0-rc.1

# Base UI brand used as a fallback env setting (not user facing) to indicate this is a non-prime install
ENV CATTLE_BASE_UI_BRAND=

# RKE2 Prime provisioning default, only set in prime installs
ENV CATTLE_BASE_RKE2_PROVISIONING_PRIME_DEFAULT=

# Cluster Autoscaler related settings, only set in prime installs
ENV CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY=
ENV CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE=

# Please update the api-ui-version in pkg/settings/settings.go when updating the version here.
ENV CATTLE_API_UI_VERSION=1.2.0

RUN mkdir -p /var/log/auditlog
ENV AUDIT_LOG_PATH=/var/log/auditlog/rancher-api-audit.log
ENV AUDIT_LOG_MAXAGE=10
ENV AUDIT_LOG_MAXBACKUP=10
ENV AUDIT_LOG_MAXSIZE=100
ENV AUDIT_LEVEL=0

RUN mkdir -p /usr/share/rancher/ui-dashboard/api-ui && \
    cd /usr/share/rancher/ui-dashboard/api-ui && \
    curl -sL "https://releases.rancher.com/api-ui/${CATTLE_API_UI_VERSION}.tar.gz" | tar xvzf - --strip-components=1 && \
    mkdir -p /usr/share/rancher/ui-dashboard/dashboard && \
    cd /usr/share/rancher/ui-dashboard/dashboard && \
    curl -sL "https://releases.rancher.com/dashboard/${CATTLE_DASHBOARD_UI_VERSION}.tar.gz" | tar xvzf - --strip-components=2 && \
    ln -s dashboard/index.html ../index.html && \
    ln -s dashboard/robots.txt ../robots.txt && \
    ln -s dashboard/humans.txt ../humans.txt && \
    ln -s dashboard/VERSION.txt ../VERSION.txt && \
    cd ../assets && \
    curl -sfL "${CATTLE_SYSTEM_AGENT_DOWNLOAD_PREFIX}/${CATTLE_SYSTEM_AGENT_VERSION}/rancher-system-agent-arm64" -O && \
    printf "%s  %s\n" "${CATTLE_SYSTEM_AGENT_CHECKSUM_arm64}" "rancher-system-agent-arm64" > rancher-system-agent-arm64.sha256 && \
    sha256sum -c rancher-system-agent-arm64.sha256 && \
    rm rancher-system-agent-arm64.sha256 && \
    curl -sfL "${CATTLE_SYSTEM_AGENT_DOWNLOAD_PREFIX}/${CATTLE_SYSTEM_AGENT_VERSION}/rancher-system-agent-amd64" -O && \
    printf "%s  %s\n" "${CATTLE_SYSTEM_AGENT_CHECKSUM_amd64}" "rancher-system-agent-amd64" > rancher-system-agent-amd64.sha256 && \
    sha256sum -c rancher-system-agent-amd64.sha256 && \
    rm rancher-system-agent-amd64.sha256 && \
    curl -sfL "${CATTLE_SYSTEM_AGENT_INSTALL_SCRIPT}" -o system-agent-install.sh && \
    printf "%s  %s\n" "${CATTLE_SYSTEM_AGENT_CHECKSUM_install}" "system-agent-install.sh" > system-agent-install.sha256 && \
    sha256sum -c system-agent-install.sha256 && \
    rm system-agent-install.sha256 && \
    curl -sfL "${CATTLE_SYSTEM_AGENT_UNINSTALL_SCRIPT}" -o system-agent-uninstall.sh && \
    printf "%s  %s\n" "${CATTLE_SYSTEM_AGENT_CHECKSUM_uninstall}" "system-agent-uninstall.sh" > system-agent-uninstall.sha256 && \
    sha256sum -c system-agent-uninstall.sha256 && \
    rm system-agent-uninstall.sha256 && \
    curl -sfL "https://github.com/rancher/wins/releases/download/${CATTLE_WINS_AGENT_VERSION}/wins.exe" -O && \
    printf "%s  %s\n" "${CATTLE_WINS_AGENT_CHECKSUM}" "wins.exe" > wins.sha256 && \
    sha256sum -c wins.sha256 && \
    rm wins.sha256 && \
    curl -sfL "https://acs-mirror.azureedge.net/csi-proxy/${CATTLE_CSI_PROXY_AGENT_VERSION}/binaries/csi-proxy-${CATTLE_CSI_PROXY_AGENT_VERSION}.tar.gz" -O && \
    printf "%s  %s\n" "${CATTLE_CSI_PROXY_AGENT_CHECKSUM}" "csi-proxy-${CATTLE_CSI_PROXY_AGENT_VERSION}.tar.gz" > csi-proxy.sha256 && \
    sha256sum -c csi-proxy.sha256 && \
    rm csi-proxy.sha256 && \
    curl -sfL "${CATTLE_WINS_AGENT_INSTALL_SCRIPT}" -o wins-agent-install.ps1 && \
    printf "%s  %s\n" "${CATTLE_WINS_AGENT_CHECKSUM_install}" "wins-agent-install.ps1" > wins-install.sha256 && \
    sha256sum -c wins-install.sha256 && \
    rm wins-install.sha256 && \
    curl -sfL "${CATTLE_WINS_AGENT_UNINSTALL_SCRIPT}" -o wins-agent-uninstall.ps1 && \
    printf "%s  %s\n" "${CATTLE_WINS_AGENT_CHECKSUM_uninstall}" "wins-agent-uninstall.ps1" > wins-agent-uninstall.sha256 && \
    sha256sum -c wins-agent-uninstall.sha256 && \
    rm wins-agent-uninstall.sha256

ENV CATTLE_CLI_URL_DARWIN=https://releases.rancher.com/cli2/${CATTLE_CLI_VERSION}/rancher-darwin-amd64-${CATTLE_CLI_VERSION}.tar.gz
ENV CATTLE_CLI_URL_LINUX=https://releases.rancher.com/cli2/${CATTLE_CLI_VERSION}/rancher-linux-amd64-${CATTLE_CLI_VERSION}.tar.gz
ENV CATTLE_CLI_URL_WINDOWS=https://releases.rancher.com/cli2/${CATTLE_CLI_VERSION}/rancher-windows-386-${CATTLE_CLI_VERSION}.zip

COPY --from=downloads /var/lib/rancher-data/driver-metadata/data.json /var/lib/rancher-data/driver-metadata/data.json

ENV SSL_CERT_DIR=/etc/rancher/ssl

ARG VERSION
ARG BASE_REGISTRY
ARG BASE_UI_BRAND
ARG RANCHER_VERSION_TYPE
ARG CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY
ARG CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE
ARG CATTLE_BASE_RKE2_PROVISIONING_PRIME_DEFAULT

ENV CATTLE_BASE_REGISTRY=$BASE_REGISTRY
ENV CATTLE_BASE_UI_BRAND=$BASE_UI_BRAND
ENV RANCHER_VERSION_TYPE=$RANCHER_VERSION_TYPE
ENV CATTLE_SERVER_VERSION=${VERSION}
ENV CATTLE_AGENT_IMAGE=${IMAGE_REPO}/rancher-agent:${VERSION}
# The webhook image built with this Rancher, installed on the local cluster (see pkg/controllers/dashboard/webhookchart).
ARG WEBHOOK_IMAGE=${IMAGE_REPO}/rancher-webhook:${VERSION}
ENV CATTLE_RANCHER_WEBHOOK_IMAGE=${WEBHOOK_IMAGE}
ENV CATTLE_SERVER_IMAGE=${IMAGE_REPO}/${IMAGE_NAME}
ENV CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY=$CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY
ENV CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE=$CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE
ENV CATTLE_BASE_RKE2_PROVISIONING_PRIME_DEFAULT=$CATTLE_BASE_RKE2_PROVISIONING_PRIME_DEFAULT

# We still create the catalogs dir
RUN mkdir -p /var/lib/rancher-data/local-catalogs

COPY --chown=root:root --chmod=0755 \
    --from=rancher-build /app/rancher /usr/bin/
COPY --chown=root:root --chmod=0755 \
    package/loglevel \
    package/entrypoint.sh \
    package/jailer.sh /usr/bin/

VOLUME /var/lib/rancher-data/local-catalogs
VOLUME /var/lib/rancher
VOLUME /var/log

LABEL "io.artifacthub.package.logo-url"="https://raw.githubusercontent.com/rancher/dashboard/master/shell/static/welcome-cow.svg" \
    "io.artifacthub.package.readme-url"="https://raw.githubusercontent.com/rancher/rancher/${VERSION}/README.md" \
    "org.opencontainers.image.description"="Rancher Manager: complete container management platform." \
    "org.opencontainers.image.title"="Rancher Manager: complete container management platform." \
    "org.opencontainers.image.source"="https://github.com/rancher/rancher" \
    "org.opencontainers.image.version"=${VERSION} \
    "org.opensuse.reference"=${IMAGE_REPO}/${IMAGE_NAME}:${VERSION}
ENTRYPOINT ["/usr/bin/entrypoint.sh"]


FROM server AS demo
ARG ETCD_UNSUPPORTED_ARCH

ENV CATTLE_SERVER_IMAGE=${IMAGE_REPO}/rancher
ENV ETCD_UNSUPPORTED_ARCH=${ETCD_UNSUPPORTED_ARCH}
ENV ETCDCTL_API=3

LABEL "org.opensuse.reference"=rancher/rancher:${VERSION}

# Replace entrypoint
COPY --chown=root:root --chmod=0755 \
    package/entrypoint-demo.sh /usr/bin/entrypoint.sh

COPY --chown=root:root --chmod=0755 \
    --from=images /src/k3s-airgap-images.tar /var/lib/rancher/k3s/agent/images/
#
# Set up K3s: copy the necessary binaries from the K3s image.
COPY --from=rancher/k3s:v1.37.4-k3s1 \
    /bin/blkid \
    /bin/bandwidth \
    /bin/cni \
    /bin/conntrack \
    /bin/containerd \
    /bin/containerd-shim-runc-v2 \
    /bin/ethtool \
    /bin/firewall \
    /bin/ip \
    /bin/ipset \
    /bin/k3s \
    /bin/losetup \
    /bin/pigz \
    /bin/runc \
    /bin/which \
    /bin/aux/iptables-apply \
    /bin/aux/iptables-detect.sh \
    /bin/aux/nft \
    /bin/aux/xtables-set-mode.sh \
    /bin/aux/xtables-legacy-multi \
    /bin/aux/xtables-nft-multi \
    /usr/bin/

RUN ln -s /usr/bin/cni /usr/bin/bridge && \
    ln -s /usr/bin/cni /usr/bin/flannel && \
    ln -s /usr/bin/cni /usr/bin/host-local && \
    ln -s /usr/bin/cni /usr/bin/loopback && \
    ln -s /usr/bin/cni /usr/bin/portmap && \
    ln -s /usr/bin/k3s /usr/bin/crictl && \
    ln -s /usr/bin/k3s /usr/bin/ctr && \
    ln -s /usr/bin/k3s /usr/bin/k3s-agent && \
    ln -s /usr/bin/k3s /usr/bin/k3s-etcd-snapshot && \
    ln -s /usr/bin/k3s /usr/bin/k3s-server && \
    ln -s /usr/bin/pigz /usr/bin/unpigz && \
    ln -s /usr/bin/iptables-detect.sh /usr/bin/ip6tables && \
    ln -s /usr/bin/iptables-apply /usr/bin/ip6tables-apply && \
    ln -s /usr/bin/xtables-legacy-multi /usr/bin/ip6tables-legacy && \
    ln -s /usr/bin/xtables-legacy-multi /usr/bin/ip6tables-legacy-restore && \
    ln -s /usr/bin/xtables-legacy-multi /usr/bin/ip6tables-legacy-save && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/ip6tables-nft && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/ip6tables-nft-restore && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/ip6tables-nft-save && \
    ln -s /usr/bin/iptables-detect.sh /usr/bin/ip6tables-restore && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/ip6tables-restore-translate && \
    ln -s /usr/bin/iptables-detect.sh /usr/bin/ip6tables-save && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/ip6tables-translate && \
    ln -s /usr/bin/iptables-detect.sh /usr/bin/iptables && \
    ln -s /usr/bin/xtables-legacy-multi /usr/bin/iptables-legacy && \
    ln -s /usr/bin/xtables-legacy-multi /usr/bin/iptables-legacy-restore && \
    ln -s /usr/bin/xtables-legacy-multi /usr/bin/iptables-legacy-save && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/iptables-nft && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/iptables-nft-restore && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/iptables-nft-save && \
    ln -s /usr/bin/iptables-detect.sh /usr/bin/iptables-restore && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/iptables-restore-translate && \
    ln -s /usr/bin/iptables-detect.sh /usr/bin/iptables-save && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/iptables-translate && \
    ln -s /usr/bin/xtables-nft-multi /usr/bin/xtables-monitor

RUN mkdir /root/.kube && \
    ln -s /etc/rancher/k3s/k3s.yaml /root/.kube/k3s.yaml  && \
    ln -s /etc/rancher/k3s/k3s.yaml /root/.kube/config

ENV CATTLE_ETCD_VERSION=v3.7.4
ENV CATTLE_ETCD_CHECKSUM_amd64=a0d47d07d081c12611fe69dc81a16ae8dd758401c0fe3a83d508823a1dac558e
ENV CATTLE_ETCD_CHECKSUM_arm64=3f5d12a3b4119141bd5bc80a0a895100d049d6c85a2c76b1bb767204a899024a
RUN mkdir -p /var/lib/rancher/k3s/agent/images/ && \
    case "${ARCH}" in \
        amd64) CATTLE_ETCD_CHECKSUM="${CATTLE_ETCD_CHECKSUM_amd64}" ;; \
        arm64) CATTLE_ETCD_CHECKSUM="${CATTLE_ETCD_CHECKSUM_arm64}" ;; \
        *) echo "Unsupported: ${ARCH}"; exit 1 ;; \
    esac && \
    # Rancher's SSL_CERT_DIR interferes with curl
    SSL_CERT_DIR= curl -fsSL "https://github.com/etcd-io/etcd/releases/download/${CATTLE_ETCD_VERSION}/etcd-${CATTLE_ETCD_VERSION}-linux-${ARCH}.tar.gz" > /tmp/etcd.tar.gz && \
    printf "%s  %s\n" "${CATTLE_ETCD_CHECKSUM}" "/tmp/etcd.tar.gz" > etcd.sha256 && \
    sha256sum -c etcd.sha256 && \
    rm etcd.sha256 && \
    tar xvzf /tmp/etcd.tar.gz --strip-components=1 --no-same-owner -C /usr/bin/ "etcd-${CATTLE_ETCD_VERSION}-linux-${ARCH}/etcdctl" && \
    mkdir -p /var/lib/rancher-data/driver-metadata && \
    rm /tmp/etcd.tar.gz

VOLUME /var/lib/kubelet
VOLUME /var/lib/cni


# Final agent target, extract the bci-nano chroot we prepared
FROM scratch AS agent
COPY --from=chroot-builder-agent /chroot/ /

# Explicitly set PATH, replicating the original BCI Nano base config, lost by using `FROM scratch`
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# Test that some of the dependency binaries were copied
# and are working on the target image.
RUN /usr/bin/unshare --version && \
    /usr/bin/mount --version && \
    /usr/bin/umount --version && \
    /usr/bin/nsenter --version

LABEL io.cattle.agent=true

ARG RANCHER_REPO=rancher
ARG VERSION
ENV AGENT_IMAGE=${RANCHER_REPO}/rancher-agent:${VERSION}
# The webhook image built with this Rancher, installed by the agent in the downstream cluster from the chart embedded in
# the agent binary (see pkg/controllers/dashboard/webhookchart). Same value as in the server image.
ARG WEBHOOK_IMAGE=${RANCHER_REPO}/rancher-webhook:${VERSION}
ENV CATTLE_RANCHER_WEBHOOK_IMAGE=${WEBHOOK_IMAGE}

ENV SSL_CERT_DIR=/etc/kubernetes/ssl/certs
COPY --from=downloads /var/lib/rancher-data/driver-metadata/data.json /var/lib/rancher-data/driver-metadata/data.json
COPY --from=rancher-build /app/agent /usr/bin/
COPY package/loglevel package/run.sh /usr/bin/
WORKDIR /var/lib/rancher

# We still create the catalogs dir
RUN mkdir -p /var/lib/rancher-data/local-catalogs

VOLUME /var/lib/rancher-data/local-catalogs

LABEL "io.artifacthub.package.logo-url"="https://raw.githubusercontent.com/rancher/dashboard/master/shell/static/welcome-cow.svg" \
    "io.artifacthub.package.readme-url"="https://raw.githubusercontent.com/rancher/rancher/${VERSION}/README.md" \
    "org.opencontainers.image.description"="Rancher Manager Agent: complete container management platform." \
    "org.opencontainers.image.title"="Rancher Manager Agent: complete container management platform." \
    "org.opencontainers.image.source"="https://github.com/rancher/rancher" \
    "org.opencontainers.image.version"=${VERSION} \
    "org.opensuse.reference"=${RANCHER_REPO}/rancher-agent:${VERSION}

ENTRYPOINT ["/usr/bin/run.sh"]


# Final webhook target: the rancher-webhook image, same layout as the one built from rancher/webhook (bci-nano, static
# binary, non-root). Own image, own ServiceAccount: the binary is not part of the server or agent image.
FROM final AS webhook
COPY --from=webhook-build /app/webhook /usr/bin/
USER 1000
CMD ["webhook"]
