/*
Copyright The Platform Mesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package quickstart implements "pmctl quickstart": a local Platform Mesh
// installation in a kind cluster, for demos and tests.
package quickstart

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	pmauthorization "go.platform-mesh.io/apis/authorization"

	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/klog/v2"
)

const (
	// namespace everything is installed into.
	namespace = "platform-mesh-system"

	// gatewayPort is the HTTPS port Platform Mesh is reached on, on the
	// host and inside the cluster. The kind values overlay of the operator chart
	// has it built in, so it is not configurable.
	gatewayPort = 8443
	// gatewayNodePort is the NodePort of the gateway Service; kind maps
	// 127.0.0.1:gatewayPort to it.
	gatewayNodePort = 31000

	runtimeAuto   = "auto"
	runtimeDocker = "docker"
)

// keycloakFlags are the flags that configure Keycloak, and do nothing for Dex.
var keycloakFlags = []string{"registration-allowed", "allow-unverified-emails", "set-default-password"}

var long = `Create a local Platform Mesh installation for demos and tests.

quickstart creates a kind cluster on the local container runtime (docker,
podman or nerdctl) and installs the given Platform Mesh release into it, the
way a user installs it: the platform-mesh-prerequisites and
platform-mesh-operator charts with the kind values overlay. The operator then rolls
out the release's OCM component.

Running it again against an existing cluster upgrades the installation to the
given version, and applies that version's kind values overlay.

Users log in through Dex, with a fixed set of users: it is small and starts
fast. --idp=keycloak installs Keycloak instead, as production runs it: with
it users sign up, and every organization has a realm of its own. An
installation keeps the identity provider it was created with, and releases
whose charts cannot install Dex yet get Keycloak.

OpenFGA enforces the permissions. --authorization-backend=kube uses the RBAC of
kcp instead, and installs no OpenFGA. The backend of an installation cannot be
changed either.

With --dev the installation is built from a checkout of the platform-mesh
repository (--git-root, default: the one of the current directory), whatever
is in its working tree: the images, the charts and the OCM components are
built with the checkout's own release tooling, published to a registry
container next to the cluster, and installed from there. Over an installed
release this is the upgrade test of that tree. It needs docker (no other
container runtime builds the images yet), go and task.

The kubeconfig of the cluster and the admin kubeconfig of kcp are written to
files of their own; ~/.kube/config is not touched.`

var example = `  # Install the latest release
  pmctl quickstart

  # Install a specific release
  pmctl quickstart --version=v26.10.2

  # Upgrade the installation to the current checkout
  pmctl quickstart --dev

  # The same, without building the optional components nothing installs
  pmctl quickstart --dev --skip-components=kro-composition-operator,resource-broker,terminal-controller-manager

  # Install with Keycloak as identity provider
  pmctl quickstart --idp=keycloak

  # Install with the RBAC of kcp instead of OpenFGA
  pmctl quickstart --authorization-backend=kube

  # Use podman
  pmctl quickstart --container-runtime=podman

  # Remove the installation
  pmctl quickstart delete`

// ClusterOptions identifies the kind cluster; create and delete share them.
type ClusterOptions struct {
	// Name of the kind cluster.
	Name string
	// Kubeconfig is the file the kubeconfig of the cluster is written to.
	Kubeconfig string
	// ContainerRuntime is auto, docker, podman or nerdctl.
	ContainerRuntime string
}

// AddFlags registers the cluster flags.
func (o *ClusterOptions) AddFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&o.Name, "name", o.Name, "Name of the kind cluster.")
	cmd.Flags().StringVar(&o.Kubeconfig, "kubeconfig", o.Kubeconfig, "File the kubeconfig of the cluster is written to (default \"<name>.kubeconfig\").")
	cmd.Flags().StringVar(&o.ContainerRuntime, "container-runtime", o.ContainerRuntime, "Container runtime kind uses. One of: auto|docker|podman|nerdctl.")
}

// Complete fills in the derived defaults.
func (o *ClusterOptions) Complete() {
	if o.Kubeconfig == "" {
		o.Kubeconfig = o.Name + ".kubeconfig"
	}
}

// Validate checks the cluster options.
func (o *ClusterOptions) Validate() error {
	if o.Name == "" {
		return errors.New("--name must not be empty")
	}
	switch o.ContainerRuntime {
	case runtimeAuto, runtimeDocker, "podman", "nerdctl":
		return nil
	default:
		return fmt.Errorf("--container-runtime must be one of auto|docker|podman|nerdctl, got %q", o.ContainerRuntime)
	}
}

// CAFile is where the CA certificate of the installation is written to: next
// to the kubeconfig.
func (o *ClusterOptions) CAFile() string {
	return filepath.Join(filepath.Dir(o.Kubeconfig), o.Name+"-ca.crt")
}

// KCPKubeconfig is where the admin kubeconfig of kcp is written to: next to
// the kubeconfig of the cluster.
func (o *ClusterOptions) KCPKubeconfig() string {
	return filepath.Join(filepath.Dir(o.Kubeconfig), o.Name+"-kcp.kubeconfig")
}

// Options holds the flags and dependencies of "pmctl quickstart".
type Options struct {
	genericiooptions.IOStreams
	ClusterOptions

	// Version is the Platform Mesh release, vYY.MM.P; empty means latest.
	// With Dev it is the version of the build, once that is known.
	Version string
	// SigningIdentity is the identity that made the keyless signature of
	// the release, empty derives it from Version's tag.
	SigningIdentity string
	// Dev builds the installation from the checkout at GitRoot instead of
	// installing a release.
	Dev bool
	// GitRoot is the platform-mesh checkout Dev builds.
	GitRoot string
	// ParallelBuilds is how many images Dev builds at a time.
	ParallelBuilds int
	// SkipComponents are optional components of ocm/components.yaml that
	// Dev leaves out of the build, as a release with SKIP_COMPONENTS does.
	SkipComponents []string
	// NodeImage overrides the kind node image.
	NodeImage string
	// BaseDomain is the DNS name Platform Mesh is served under. It and
	// its subdomains must resolve to 127.0.0.1 on the host.
	BaseDomain string
	// ChartRepository holds the Platform Mesh Helm charts: an oci://
	// reference, or a local directory of charts.
	ChartRepository string
	// OCMRepository is the OCI registry the operator reads the Platform
	// Mesh OCM components from.
	OCMRepository string
	// IDP is the identity provider users log in with: dex or keycloak.
	// Empty keeps the one of an existing installation, and is dex for a new
	// one whose charts can install it; install settles it.
	IDP string
	// AuthorizationBackend enforces the permissions: openfga or kube.
	// Empty keeps the one of an existing installation, and is openfga for a
	// new one; install settles it.
	AuthorizationBackend string
	// RegistrationAllowed lets users sign up in the portal. It, and the two
	// below, are for Keycloak: Dex has static users.
	RegistrationAllowed bool
	// AllowUnverifiedEmails lets users log in without a verified email.
	// The installation has no SMTP server to verify one with.
	AllowUnverifiedEmails bool
	// SetDefaultPassword gives the users of a new organization the
	// temporary password "password". The installation has no SMTP server
	// to send them an invitation with.
	SetDefaultPassword bool
	// ServiceValues are chart values merged over the services of the
	// service configuration, by service name: spec.values.services.<name>.values of the
	// PlatformMesh resource. Charts older than that field ignore them.
	ServiceValues map[string]map[string]any
	// ServiceDependsOn are the services a configured service is
	// installed after, by service name: spec.values.services.<name>.dependsOn
	// of the PlatformMesh resource.
	ServiceDependsOn map[string][]string
	// Timeout bounds the whole run.
	Timeout time.Duration
	// StallTimeout is how long a HelmRelease may keep failing before the
	// run gives up; zero waits for Timeout.
	StallTimeout time.Duration

	// keycloakFlags are the Keycloak flags given on the command line.
	keycloakFlags []string

	progress progress
}

// NewOptions returns Options with defaults.
func NewOptions(streams genericiooptions.IOStreams) *Options {
	return &Options{
		IOStreams: streams,
		ClusterOptions: ClusterOptions{
			Name:             "platform-mesh",
			ContainerRuntime: runtimeAuto,
		},
		BaseDomain:            "pm.127-0-0-1.sslip.io",
		ChartRepository:       "oci://ghcr.io/platform-mesh/helm-charts",
		OCMRepository:         "ghcr.io/platform-mesh",
		RegistrationAllowed:   true,
		AllowUnverifiedEmails: true,
		SetDefaultPassword:    true,
		ParallelBuilds:        2,
		Timeout:               45 * time.Minute,
		StallTimeout:          10 * time.Minute,
	}
}

// NewQuickstartCommand returns the "pmctl quickstart" command.
func NewQuickstartCommand(streams genericiooptions.IOStreams) *cobra.Command {
	o := NewOptions(streams)
	cmd := &cobra.Command{
		Use:     "quickstart",
		Short:   "Create a local Platform Mesh installation in a kind cluster",
		Long:    long,
		Example: example,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.Complete(cmd, args); err != nil {
				return err
			}
			if err := o.Validate(); err != nil {
				return err
			}
			return o.Run(cmd.Context())
		},
	}
	o.AddFlags(cmd)
	cmd.Flags().StringVar(&o.Version, "version", o.Version, "Platform Mesh release to install, e.g. v26.10.2 (default: the latest release).")
	cmd.Flags().StringVar(&o.SigningIdentity, "signing-identity", o.SigningIdentity, "Identity that made the keyless signature of --version, e.g. https://github.com/platform-mesh/platform-mesh/.github/workflows/job-publish.yml@refs/heads/main for a prerelease (default: the release tag of --version).")
	cmd.Flags().BoolVar(&o.Dev, "dev", o.Dev, "Build and install the working tree of the checkout at --git-root instead of a release. Needs docker.")
	cmd.Flags().StringVar(&o.GitRoot, "git-root", o.GitRoot, "platform-mesh checkout that --dev builds (default: the repository of the current directory).")
	cmd.Flags().IntVar(&o.ParallelBuilds, "parallel-build", o.ParallelBuilds, "Number of images --dev builds at a time.")
	cmd.Flags().StringSliceVar(&o.SkipComponents, "skip-components", o.SkipComponents, "Optional components of ocm/components.yaml that --dev does not build, e.g. terminal-controller-manager. They cannot be enabled in the installation.")
	cmd.Flags().StringVar(&o.NodeImage, "node-image", o.NodeImage, "kind node image (default: the one of the built-in kind version).")
	cmd.Flags().StringVar(&o.BaseDomain, "base-domain", o.BaseDomain, "DNS name Platform Mesh is served under. It and its subdomains must resolve to 127.0.0.1.")
	cmd.Flags().StringVar(&o.ChartRepository, "chart-repository", o.ChartRepository, "Repository of the Platform Mesh Helm charts: an oci:// reference or a local directory.")
	cmd.Flags().StringVar(&o.OCMRepository, "ocm-repository", o.OCMRepository, "OCI registry the Platform Mesh OCM components are read from.")
	cmd.Flags().StringVar(&o.IDP, "idp", o.IDP, "Identity provider users log in with. One of: dex|keycloak. dex is small and has static users, keycloak is what production runs (default: the one of the existing installation, dex for a new one).")
	cmd.Flags().StringVar(&o.AuthorizationBackend, "authorization-backend", o.AuthorizationBackend, "Engine that enforces permissions. One of: openfga|kube. kube is the RBAC of kcp, without OpenFGA (default: the one of the existing installation, openfga for a new one).")
	cmd.Flags().BoolVar(&o.RegistrationAllowed, "registration-allowed", o.RegistrationAllowed, "With --idp=keycloak: let users sign up in the portal.")
	cmd.Flags().BoolVar(&o.AllowUnverifiedEmails, "allow-unverified-emails", o.AllowUnverifiedEmails, "With --idp=keycloak: let users log in without a verified email; the installation has no SMTP server to verify one with.")
	cmd.Flags().BoolVar(&o.SetDefaultPassword, "set-default-password", o.SetDefaultPassword, "With --idp=keycloak: give the users of a new organization the temporary password \"password\"; the installation has no SMTP server to send invitations with.")
	cmd.Flags().DurationVar(&o.Timeout, "timeout", o.Timeout, "Time to wait for the installation to become ready.")
	cmd.Flags().DurationVar(&o.StallTimeout, "stall-timeout", o.StallTimeout, "Give up when a HelmRelease has been failing for this long; 0 waits for --timeout.")

	cmd.MarkFlagsMutuallyExclusive("dev", "version")

	cmd.AddCommand(NewDeleteCommand(streams))
	return cmd
}

// Complete fills in the fields that are derived from the command line.
func (o *Options) Complete(cmd *cobra.Command, _ []string) error {
	o.ClusterOptions.Complete()
	if cmd != nil {
		for _, flag := range keycloakFlags {
			if cmd.Flags().Changed(flag) {
				o.keycloakFlags = append(o.keycloakFlags, flag)
			}
		}
	}
	// Releases are tagged vYY.MM.P in git; charts and components carry
	// the version without the prefix.
	o.Version = strings.TrimPrefix(o.Version, "v")
	o.ChartRepository = strings.TrimSuffix(o.ChartRepository, "/")

	if o.Dev {
		dir := o.GitRoot
		if dir == "" {
			dir = "."
		}
		root, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
		if err != nil {
			return fmt.Errorf("--dev needs a platform-mesh checkout, and %q is not in a git repository (see --git-root)", dir)
		}
		o.GitRoot = strings.TrimSpace(string(root))

		// The build is docker only, and the registry it publishes to has
		// to sit next to the kind node. So kind does not get to pick
		// another runtime (KIND_EXPERIMENTAL_PROVIDER, or docker not
		// running); Validate fails when docker is not usable.
		if o.ContainerRuntime == runtimeAuto {
			o.ContainerRuntime = runtimeDocker
		}
	}
	return nil
}

// Validate checks the options.
func (o *Options) Validate() error {
	if err := o.ClusterOptions.Validate(); err != nil {
		return err
	}
	if o.BaseDomain == "" {
		return errors.New("--base-domain must not be empty")
	}
	if o.ChartRepository == "" {
		return errors.New("--chart-repository must not be empty")
	}
	if o.OCMRepository == "" {
		return errors.New("--ocm-repository must not be empty")
	}
	switch o.IDP {
	case "", IDPDex, IDPKeycloak:
	default:
		return fmt.Errorf("--idp must be one of %s|%s, got %q", IDPDex, IDPKeycloak, o.IDP)
	}
	if o.AuthorizationBackend != "" {
		if _, err := pmauthorization.ParseBackend(o.AuthorizationBackend); err != nil {
			return fmt.Errorf("--authorization-backend: %w", err)
		}
	}
	if o.StallTimeout < 0 {
		return errors.New("--stall-timeout must not be negative")
	}
	if o.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	if o.ParallelBuilds < 1 {
		return errors.New("--parallel-build must be at least 1")
	}
	if !o.Dev {
		if o.GitRoot != "" {
			return errors.New("--git-root is only used with --dev")
		}
		if len(o.SkipComponents) > 0 {
			return errors.New("--skip-components is only used with --dev")
		}
		return nil
	}
	if o.Version != "" {
		return errors.New("--dev builds the checkout and --version installs a release: use one of them")
	}
	if o.SigningIdentity != "" {
		return errors.New("--signing-identity is only used with --version, not --dev")
	}
	if o.ContainerRuntime != runtimeDocker {
		return fmt.Errorf("--dev only works with docker for now, not %s", o.ContainerRuntime)
	}
	if _, err := os.Stat(filepath.Join(o.GitRoot, "ocm", "components.yaml")); err != nil {
		return fmt.Errorf("%s is not a platform-mesh checkout: %w", o.GitRoot, err)
	}
	for _, tool := range []string{"docker", "go", "task"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("--dev needs %s: %w", tool, err)
		}
	}
	return requireDocker()
}

// requireDocker fails unless the docker CLI is docker and reaches a docker
// daemon. --dev builds with "docker buildx" and runs its registry with
// docker; another runtime behind the name (podman-docker) or a stopped daemon
// would only fail later, and less clearly.
func requireDocker() error {
	out, err := exec.Command("docker", "version", "--format", "{{.Client.Version}} {{.Server.Version}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("--dev needs a running docker daemon: %w: %s", err, strings.TrimSpace(string(out)))
	}
	// podman answers for docker when podman-docker is installed.
	if out, err := exec.Command("docker", "--version").Output(); err == nil && strings.Contains(strings.ToLower(string(out)), "podman") {
		return fmt.Errorf("--dev only works with docker for now, and the docker command is %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// Run creates the cluster and installs Platform Mesh into it.
func (o *Options) Run(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()

	helm, err := newHelmClient(o.Kubeconfig, namespace)
	if err != nil {
		return err
	}
	if o.Version == "" && !o.Dev {
		if o.Version, err = helm.latestVersion(o.chartRef(operatorChart)); err != nil {
			return fmt.Errorf("finding the latest release (use --version to name one): %w", err)
		}
	}

	if err := o.createCluster(); err != nil {
		return err
	}

	src := o.release()
	if o.Dev {
		if src, err = o.buildSnapshot(ctx); err != nil {
			return err
		}
		o.Version = src.version
	}

	_, _ = fmt.Fprintf(o.ErrOut, "Installing Platform Mesh %s ...\n", o.Version)
	previousVersion, err := o.install(ctx, helm, src)
	if err != nil {
		return err
	}
	if err := o.waitReady(ctx, previousVersion); err != nil {
		return err
	}

	o.printSummary(src)
	return nil
}

// URL is the address of the portal.
func (o *Options) URL() string {
	return "https://" + net.JoinHostPort(o.BaseDomain, strconv.Itoa(gatewayPort)) + "/"
}

// logf prints a debug line, shown with -v=1 or higher.
func (o *Options) logf(format string, args ...any) {
	if !klog.V(1).Enabled() {
		return
	}
	_, _ = fmt.Fprintf(o.ErrOut, ">>> "+format+"\n", args...)
}

func (o *Options) printSummary(src *source) {
	details := ""
	for _, line := range src.details {
		details += "  " + line + "\n"
	}
	idp := "Keycloak admin  " + o.URL() + "keycloak/admin/"
	login := ""
	if o.IDP == IDPDex {
		idp = "Dex             " + o.DexIssuer()
		login = fmt.Sprintf("\nLog in as %s, with the password %q.\n", strings.Join(DexUsers(), ", "), DexPassword)
	}
	_, _ = fmt.Fprintf(o.Out, `
Platform Mesh %[1]s is ready.

  Portal          %[2]s
  %[11]s
  Authorization   %[13]s
  kcp API         https://kcp.api.%[3]s:%[4]d

  Kubeconfig      %[5]s
  kcp kubeconfig  %[10]s
  CA certificate  %[6]s
%[9]s%[12]s
Next steps:

  export KUBECONFIG=%[5]s
  kubectl -n %[7]s get platformmeshes

  export KUBECONFIG=%[10]s
  kubectl get workspaces

The certificates are issued by a CA created for this installation: trust
%[6]s, or accept the browser warning.

Remove the installation with:

  pmctl quickstart delete --name %[8]s
`, o.Version, o.URL(), o.BaseDomain, gatewayPort, o.Kubeconfig, o.CAFile(), namespace, o.Name, details, o.KCPKubeconfig(), idp, login, o.AuthorizationBackend)
}
