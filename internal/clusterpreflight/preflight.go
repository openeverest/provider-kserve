package clusterpreflight

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
)

var ErrBlocked = errors.New("provider cluster preflight blocked the operation")

type Severity string

const (
	Warning Severity = "warning"
	Error   Severity = "error"
)

type Issue struct {
	Severity Severity
	Message  string
}

type Options struct {
	ReleaseName                         string `json:"releaseName"`
	ReleaseNamespace                    string `json:"releaseNamespace"`
	IsUpgrade                           bool   `json:"isUpgrade"`
	ManageKServeCRDs                    bool   `json:"manageKServeCRDs"`
	ManageInferenceServiceController    bool   `json:"manageInferenceServiceController"`
	ManageLLMInferenceServiceController bool   `json:"manageLLMInferenceServiceController"`
	ManageCertManager                   bool   `json:"manageCertManager"`
	AIGatewayEnabled                    bool   `json:"aiGatewayEnabled"`
	ManageEnvoyGateway                  bool   `json:"manageEnvoyGateway"`
	ManageAIGateway                     bool   `json:"manageAIGateway"`
	ManageLWS                           bool   `json:"manageLWS"`
}

type Matrix struct {
	Current struct {
		OpenEverest string `json:"openEverest"`
		Kubernetes  struct {
			Minimum string `json:"minimum"`
			Maximum string `json:"maximum"`
		} `json:"kubernetes"`
		KServe struct {
			Chart string `json:"chart"`
		} `json:"kserve"`
		Dependencies []struct {
			Name            string `json:"name"`
			Version         string `json:"version"`
			ChartDependency string `json:"chartDependency"`
			Tested          bool   `json:"tested"`
		} `json:"dependencies"`
	} `json:"current"`
}

type ServerVersioner interface {
	ServerVersion() (*version.Info, error)
}

type environment struct {
	deployments []appsv1.Deployment
	crds        map[string]*unstructured.Unstructured
}

func Run(ctx context.Context, matrixPath, optionsPath string) error {
	matrix, err := loadJSON[Matrix](matrixPath)
	if err != nil {
		return fmt.Errorf("cluster preflight: loading compatibility matrix: %w", err)
	}
	options, err := loadJSON[Options](optionsPath)
	if err != nil {
		return fmt.Errorf("cluster preflight: loading chart options: %w", err)
	}

	cfg, err := config.GetConfig()
	if err != nil {
		return fmt.Errorf("cluster preflight: loading Kubernetes config: %w", err)
	}
	cl, err := client.New(cfg, client.Options{Scheme: clientScheme()})
	if err != nil {
		return fmt.Errorf("cluster preflight: creating Kubernetes client: %w", err)
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return fmt.Errorf("cluster preflight: creating discovery client: %w", err)
	}

	issues, err := Check(ctx, cl, discoveryClient, matrix, options)
	if err != nil {
		return fmt.Errorf("cluster preflight: checking cluster: %w", err)
	}
	WriteReport(os.Stdout, issues)
	for _, issue := range issues {
		if issue.Severity == Error {
			return ErrBlocked
		}
	}
	return nil
}

func Check(
	ctx context.Context,
	cl client.Client,
	discoveryClient ServerVersioner,
	matrix Matrix,
	options Options,
) ([]Issue, error) {
	env, err := readEnvironment(ctx, cl)
	if err != nil {
		return nil, err
	}
	var issues []Issue

	issues = append(issues, checkKubernetesVersion(discoveryClient, matrix.Current.Kubernetes.Minimum, matrix.Current.Kubernetes.Maximum)...)
	issues = append(issues, checkOpenEverest(env, matrix)...)
	issues = append(issues, checkKServe(env, matrix, options)...)
	issues = append(issues, checkCertManager(env, matrix, options)...)
	issues = append(issues, checkAIGateway(env, matrix, options)...)
	issues = append(issues, checkLWS(env, matrix, options)...)
	return issues, nil
}

func WriteReport(w io.Writer, issues []Issue) {
	var errors, warnings int
	for _, issue := range issues {
		marker := "WARN"
		if issue.Severity == Error {
			marker = "BLOCK"
			errors++
		} else {
			warnings++
		}
		_, _ = fmt.Fprintf(w, "%s: %s\n", marker, issue.Message)
	}
	if errors > 0 {
		_, _ = fmt.Fprintf(w, "Result: BLOCKED (%d error(s), %d warning(s)); Helm will apply no chart changes.\n", errors, warnings)
		return
	}
	_, _ = fmt.Fprintf(w, "Result: OK (%d warning(s)); chart installation may proceed.\n", warnings)
}

func clientScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	return scheme
}

func loadJSON[T any](path string) (T, error) {
	var out T
	data, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, err
	}
	return out, nil
}

func readEnvironment(ctx context.Context, cl client.Client) (environment, error) {
	crdList := &unstructured.UnstructuredList{}
	crdList.SetAPIVersion("apiextensions.k8s.io/v1")
	crdList.SetKind("CustomResourceDefinitionList")
	if err := cl.List(ctx, crdList); err != nil {
		return environment{}, fmt.Errorf("listing CRDs: %w", err)
	}
	crds := make(map[string]*unstructured.Unstructured, len(crdList.Items))
	for i := range crdList.Items {
		crd := crdList.Items[i].DeepCopy()
		crds[crd.GetName()] = crd
	}

	// Deployments are listed for the dependencies the chart can bundle or
	// expects (KServe, cert-manager, the gateways, LWS), never for core.
	deploymentList := &appsv1.DeploymentList{}
	if err := cl.List(ctx, deploymentList); err != nil {
		return environment{}, fmt.Errorf("listing Deployments: %w", err)
	}
	return environment{deployments: deploymentList.Items, crds: crds}, nil
}

func checkKubernetesVersion(discoveryClient ServerVersioner, minimum, maximum string) []Issue {
	server, err := discoveryClient.ServerVersion()
	if err != nil {
		return []Issue{{Severity: Error, Message: fmt.Sprintf("cannot read Kubernetes server version: %v", err)}}
	}
	major, minor, err := serverMajorMinor(server)
	if err != nil {
		return []Issue{{Severity: Error, Message: err.Error()}}
	}
	minMajor, minMinor, err := parseMajorMinor(minimum)
	if err != nil {
		return []Issue{{Severity: Error, Message: fmt.Sprintf("invalid minimum Kubernetes version %q in compatibility matrix", minimum)}}
	}
	maxMajor, maxMinor, err := parseMajorMinor(maximum)
	if err != nil {
		return []Issue{{Severity: Error, Message: fmt.Sprintf("invalid maximum Kubernetes version %q in compatibility matrix", maximum)}}
	}
	if majorLess(major, minor, minMajor, minMinor) {
		return []Issue{{Severity: Error, Message: fmt.Sprintf(
			"Kubernetes %d.%d is older than the minimum supported version %s",
			major, minor, minimum,
		)}}
	}
	if majorLess(maxMajor, maxMinor, major, minor) {
		return []Issue{{Severity: Warning, Message: fmt.Sprintf(
			"Kubernetes %d.%d is newer than the latest tested version %s",
			major, minor, maximum,
		)}}
	}
	return nil
}

// openEverestVersionLabel is the label the openeverest-crds chart puts on each
// of core's CRDs with the release it installed. Core's raw CRD manifests
// (api/crds) do not carry it, so CRDs applied with kubectl or GitOps lack it.
const openEverestVersionLabel = "openeverest.io/version"

// checkOpenEverest finds core through its CRDs: they exist in every install,
// whatever namespace core runs in and whatever its Deployments are named. The
// release is the openeverest.io/version label of the Provider CRD. A missing
// label only warns: core works with CRDs applied without the chart, and a
// release other than the tested one only warns too.
func checkOpenEverest(env environment, matrix Matrix) []Issue {
	var issues []Issue
	for _, name := range []string{
		"providers.core.openeverest.io",
		"instances.core.openeverest.io",
	} {
		if env.crds[name] == nil {
			issues = append(issues, Issue{
				Severity: Error,
				Message:  fmt.Sprintf("required OpenEverest CRD %s is missing; install the supported OpenEverest release first", name),
			})
		}
	}
	providers := env.crds["providers.core.openeverest.io"]
	if providers == nil {
		return issues
	}
	installed := providers.GetLabels()[openEverestVersionLabel]
	if installed == "" {
		return append(issues, Issue{
			Severity: Warning,
			Message: fmt.Sprintf(
				"OpenEverest release is unknown: CRD providers.core.openeverest.io has no %s label, which only the openeverest-crds chart sets, so its CRDs were applied without the chart (for example with kubectl or GitOps); make sure OpenEverest is the tested version %s",
				openEverestVersionLabel, matrix.Current.OpenEverest,
			),
		})
	}
	if strings.TrimPrefix(installed, "v") != strings.TrimPrefix(matrix.Current.OpenEverest, "v") {
		issues = append(issues, Issue{
			Severity: Warning,
			Message: fmt.Sprintf(
				"OpenEverest %s is not the tested version %s",
				installed, matrix.Current.OpenEverest,
			),
		})
	}
	return issues
}

func checkKServe(env environment, matrix Matrix, options Options) []Issue {
	crdNames := []string{
		"inferenceservices.serving.kserve.io",
		"llminferenceservices.serving.kserve.io",
		"llminferenceserviceconfigs.serving.kserve.io",
		"clusterservingruntimes.serving.kserve.io",
		"clusterstoragecontainers.serving.kserve.io",
	}
	var issues []Issue
	for _, name := range crdNames {
		issues = append(issues, checkCRDOwnership(env, name, "provider-kserve-crds", options.ManageKServeCRDs)...)
	}

	issues = append(issues, checkManagedDeployments(
		env,
		[]string{"kserve-controller-manager"},
		matrix.Current.KServe.Chart,
		options.ManageInferenceServiceController,
		Error,
		options,
	)...)
	issues = append(issues, checkManagedDeployments(
		env,
		[]string{"llmisvc-controller-manager"},
		matrix.Current.KServe.Chart,
		options.ManageLLMInferenceServiceController,
		Error,
		options,
	)...)
	return issues
}

func checkCertManager(env environment, matrix Matrix, options Options) []Issue {
	crdNames := []string{
		"certificates.cert-manager.io",
		"certificaterequests.cert-manager.io",
	}
	controllerNames := []string{"cert-manager", "cert-manager-cainjector", "cert-manager-webhook"}
	var issues []Issue
	if options.ManageCertManager {
		if options.IsUpgrade {
			for _, name := range crdNames {
				issues = append(issues, requireCRD(env, name, "cert-manager")...)
			}
		}
		issues = append(issues, checkManagedDeployments(
			env, controllerNames, dependencyVersion(matrix, "cert-manager"), true, Warning, options,
		)...)
		return issues
	}
	for _, name := range crdNames {
		if env.crds[name] == nil {
			issues = append(issues, Issue{
				Severity: Error,
				Message:  fmt.Sprintf("cert-manager CRD %s is missing; install cert-manager before provider-kserve", name),
			})
		}
	}
	found := deploymentsNamed(env.deployments, controllerNames)
	if len(found) == 0 {
		issues = append(issues, Issue{
			Severity: Error,
			Message:  "cert-manager controller is not running; install cert-manager before provider-kserve",
		})
	} else {
		expected := dependencyVersion(matrix, "cert-manager")
		for i := range found {
			if !deploymentUsesVersion(&found[i], expected) {
				issues = append(issues, Issue{
					Severity: Warning,
					Message: fmt.Sprintf(
						"cert-manager Deployment %s/%s is not the tested version %s",
						found[i].Namespace, found[i].Name, expected,
					),
				})
			}
		}
	}
	return issues
}

func checkAIGateway(env environment, matrix Matrix, options Options) []Issue {
	if !options.AIGatewayEnabled {
		return nil
	}
	var issues []Issue
	gatewayCRDs := []string{
		"gateways.gateway.networking.k8s.io",
		"httproutes.gateway.networking.k8s.io",
		"backends.gateway.envoyproxy.io",
		"backendtrafficpolicies.gateway.envoyproxy.io",
		"securitypolicies.gateway.envoyproxy.io",
	}
	aiGatewayCRDs := []string{
		"aigatewayroutes.aigateway.envoyproxy.io",
		"aiservicebackends.aigateway.envoyproxy.io",
	}
	envoyVersion := dependencyVersion(matrix, "gateway-helm")
	aiGatewayVersion := dependencyVersion(matrix, "ai-gateway-helm")

	issues = append(issues, checkManagedDeployments(
		env, []string{"envoy-gateway"}, envoyVersion, options.ManageEnvoyGateway, Warning, options,
	)...)
	issues = append(issues, checkManagedDeployments(
		env, []string{"ai-gateway-controller"}, aiGatewayVersion, options.ManageAIGateway, Warning, options,
	)...)

	if !options.ManageEnvoyGateway || options.IsUpgrade {
		for _, name := range gatewayCRDs {
			issues = append(issues, requireCRD(env, name, "Envoy Gateway")...)
		}
	}
	if !options.ManageAIGateway {
		for _, name := range aiGatewayCRDs {
			issues = append(issues, requireCRD(env, name, "Envoy AI Gateway")...)
		}
	}
	return issues
}

func checkLWS(env environment, matrix Matrix, options Options) []Issue {
	if !options.ManageLWS {
		return nil
	}
	issues := checkManagedDeployments(
		env, []string{"lws-controller-manager"}, dependencyVersion(matrix, "lws"), true, Warning, options,
	)
	if options.IsUpgrade {
		issues = append(issues, requireCRD(env, "leaderworkersets.leaderworkerset.x-k8s.io", "LWS")...)
	}
	return issues
}

func checkCRDOwnership(env environment, name, fieldManager string, managed bool) []Issue {
	crd := env.crds[name]
	if !managed {
		return requireCRD(env, name, "KServe")
	}
	if crd == nil {
		return nil
	}
	for _, entry := range crd.GetManagedFields() {
		if entry.Manager == fieldManager {
			return nil
		}
	}
	return []Issue{{
		Severity: Error,
		Message: fmt.Sprintf(
			"CRD %s already exists but is not owned by %s; set kserveCRDs.install=false and select platform-managed mode, or migrate its field ownership first",
			name, fieldManager,
		),
	}}
}

func requireCRD(env environment, name, component string) []Issue {
	if env.crds[name] != nil {
		return nil
	}
	return []Issue{{
		Severity: Error,
		Message:  fmt.Sprintf("%s CRD %s is missing", component, name),
	}}
}

// checkManagedDeployments reports a second copy of a controller the chart
// manages, and an external one that is missing. mismatch is the severity of an
// external controller at another version than the tested one.
func checkManagedDeployments(
	env environment,
	names []string,
	expectedVersion string,
	managed bool,
	mismatch Severity,
	options Options,
) []Issue {
	found := deploymentsNamed(env.deployments, names)
	if managed {
		var issues []Issue
		for i := range found {
			deployment := &found[i]
			if ownedByRelease(deployment, options) {
				if expectedVersion != "" && !deploymentUsesVersion(deployment, expectedVersion) {
					issues = append(issues, Issue{
						Severity: Warning,
						Message: fmt.Sprintf(
							"owned Deployment %s/%s uses a different image version before the upgrade; it will be reconciled to %s",
							deployment.Namespace, deployment.Name, expectedVersion,
						),
					})
				}
				continue
			}
			issues = append(issues, Issue{
				Severity: Error,
				Message: fmt.Sprintf(
					"Deployment %s/%s owns the same controller as this chart; disable the bundled controller or remove the conflicting installation",
					deployment.Namespace, deployment.Name,
				),
			})
		}
		return issues
	}
	if len(found) == 0 {
		return []Issue{{
			Severity: Error,
			Message:  fmt.Sprintf("external controller Deployment %s is missing", strings.Join(names, " or ")),
		}}
	}
	if expectedVersion == "" {
		return nil
	}
	var issues []Issue
	for i := range found {
		deployment := &found[i]
		if !deploymentUsesVersion(deployment, expectedVersion) {
			issues = append(issues, Issue{
				Severity: mismatch,
				Message: fmt.Sprintf(
					"external controller Deployment %s/%s is not the tested version %s",
					deployment.Namespace, deployment.Name, expectedVersion,
				),
			})
		}
	}
	return issues
}

func deploymentsNamed(deployments []appsv1.Deployment, names []string) []appsv1.Deployment {
	nameSet := make(map[string]struct{}, len(names))
	for _, name := range names {
		nameSet[name] = struct{}{}
	}
	var found []appsv1.Deployment
	for _, deployment := range deployments {
		if _, ok := nameSet[deployment.Name]; ok {
			found = append(found, deployment)
		}
	}
	return found
}

func ownedByRelease(deployment *appsv1.Deployment, options Options) bool {
	if deployment.Namespace != options.ReleaseNamespace {
		return false
	}
	return deployment.Labels["app.kubernetes.io/instance"] == options.ReleaseName ||
		deployment.Annotations["meta.helm.sh/release-name"] == options.ReleaseName
}

func deploymentUsesVersion(deployment *appsv1.Deployment, expected string) bool {
	for _, container := range append(deployment.Spec.Template.Spec.InitContainers, deployment.Spec.Template.Spec.Containers...) {
		actual := strings.TrimPrefix(imageVersion(container.Image), "v")
		if actual == strings.TrimPrefix(expected, "v") && actual != "" {
			return true
		}
	}
	return false
}

func imageVersion(image string) string {
	name, _, _ := strings.Cut(image, "@")
	colon := strings.LastIndex(name, ":")
	slash := strings.LastIndex(name, "/")
	if colon <= slash {
		return ""
	}
	return name[colon+1:]
}

func dependencyVersion(matrix Matrix, chartDependency string) string {
	for _, dep := range matrix.Current.Dependencies {
		if dep.ChartDependency == chartDependency {
			return dep.Version
		}
	}
	return ""
}

func serverMajorMinor(info *version.Info) (int, int, error) {
	major, minor, err := parseMajorMinor(info.Major + "." + strings.TrimRight(info.Minor, "+"))
	if err != nil {
		return 0, 0, fmt.Errorf("cannot parse Kubernetes server version %q", info.GitVersion)
	}
	return major, minor, nil
}

func parseMajorMinor(raw string) (int, int, error) {
	parts := strings.Split(strings.TrimPrefix(raw, "v"), ".")
	if len(parts) < 2 {
		return 0, 0, errors.New("version does not contain major and minor")
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, err
	}
	minor := strings.TrimSuffix(parts[1], "+")
	for i, char := range minor {
		if char < '0' || char > '9' {
			minor = minor[:i]
			break
		}
	}
	minorValue, err := strconv.Atoi(minor)
	if err != nil {
		return 0, 0, err
	}
	return major, minorValue, nil
}

func majorLess(major, minor, otherMajor, otherMinor int) bool {
	return major < otherMajor || major == otherMajor && minor < otherMinor
}
