package clusterpreflight

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type staticDiscovery struct {
	major string
	minor string
}

func (d staticDiscovery) ServerVersion() (*version.Info, error) {
	return &version.Info{
		Major:      d.major,
		Minor:      d.minor,
		GitVersion: "v" + d.major + "." + d.minor + ".0",
	}, nil
}

func TestCheckAllowsFreshProviderManagedInstall(t *testing.T) {
	objects := requiredPrerequisites()
	cl := fakeClient(t, objects...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "34"}, testMatrix(), managedOptions())
	if err != nil {
		t.Fatal(err)
	}
	assertNoErrors(t, issues)
}

func TestCheckRejectsExistingExternallyManagedKServeCRD(t *testing.T) {
	objects := append(requiredPrerequisites(), crd("inferenceservices.serving.kserve.io", "platform-owner"))
	objects = append(objects, deployment("other", "kserve-controller-manager", "kserve/kserve-controller:v0.21.0"))
	objects = append(objects, deployment("other", "llmisvc-controller-manager", "kserve/llmisvc-controller:v0.21.0"))
	cl := fakeClient(t, objects...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "34"}, testMatrix(), managedOptions())
	if err != nil {
		t.Fatal(err)
	}
	assertIssue(t, issues, "is not owned by provider-kserve-crds")
	assertIssue(t, issues, "owns the same controller")
}

func TestCheckRequiresExternalKServeStackAtSupportedVersion(t *testing.T) {
	objects := requiredPrerequisites()
	options := managedOptions()
	options.ManageKServeCRDs = false
	options.ManageInferenceServiceController = false
	options.ManageLLMInferenceServiceController = false
	objects = append(objects,
		crd("inferenceservices.serving.kserve.io", "platform-owner"),
		crd("llminferenceservices.serving.kserve.io", "platform-owner"),
		crd("llminferenceserviceconfigs.serving.kserve.io", "platform-owner"),
		crd("clusterservingruntimes.serving.kserve.io", "platform-owner"),
		crd("clusterstoragecontainers.serving.kserve.io", "platform-owner"),
		deployment("platform", "kserve-controller-manager", "kserve/kserve-controller:v0.20.0"),
		deployment("platform", "llmisvc-controller-manager", "kserve/llmisvc-controller:v0.21.0"),
	)
	cl := fakeClient(t, objects...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "34"}, testMatrix(), options)
	if err != nil {
		t.Fatal(err)
	}
	assertError(t, issues, "is not the tested version v0.21.0")
}

func TestCheckRejectsKubernetesBelowMinimum(t *testing.T) {
	cl := fakeClient(t, requiredPrerequisites()...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "31"}, testMatrix(), managedOptions())
	if err != nil {
		t.Fatal(err)
	}
	assertError(t, issues, "older than the minimum supported version")
}

func TestCheckWarnsAboutUntestedVersions(t *testing.T) {
	options := managedOptions()
	options.AIGatewayEnabled = true
	cl := fakeClient(t,
		coreCRD("providers.core.openeverest.io", "2.0.0-alpha.9"),
		coreCRD("instances.core.openeverest.io", "2.0.0-alpha.9"),
		crd("certificates.cert-manager.io", "platform"),
		crd("certificaterequests.cert-manager.io", "platform"),
		crd("gateways.gateway.networking.k8s.io", "platform"),
		crd("httproutes.gateway.networking.k8s.io", "platform"),
		crd("backends.gateway.envoyproxy.io", "platform"),
		crd("backendtrafficpolicies.gateway.envoyproxy.io", "platform"),
		crd("securitypolicies.gateway.envoyproxy.io", "platform"),
		crd("aigatewayroutes.aigateway.envoyproxy.io", "platform"),
		crd("aiservicebackends.aigateway.envoyproxy.io", "platform"),
		deployment("cert-manager", "cert-manager", "quay.io/jetstack/cert-manager-controller:v1.22.0"),
		deployment("envoy", "envoy-gateway", "docker.io/envoyproxy/gateway:v1.9.9"),
		deployment("envoy", "ai-gateway-controller", "docker.io/envoyproxy/ai-gateway-controller:v1.2.9"),
	)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "37"}, testMatrix(), options)
	if err != nil {
		t.Fatal(err)
	}
	assertNoErrors(t, issues)
	for _, want := range []string{
		"Kubernetes 1.37 is newer than the latest tested version 1.36",
		"OpenEverest 2.0.0-alpha.9 is not the tested version v2.0.0-alpha.1",
		"cert-manager Deployment cert-manager/cert-manager is not the tested version",
		"Deployment envoy/envoy-gateway is not the tested version",
		"Deployment envoy/ai-gateway-controller is not the tested version",
	} {
		assertIssue(t, issues, want)
	}
}

func TestCheckRequiresExternalAIGatewayPrerequisites(t *testing.T) {
	options := managedOptions()
	options.AIGatewayEnabled = true
	cl := fakeClient(t, requiredPrerequisites()...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "34"}, testMatrix(), options)
	if err != nil {
		t.Fatal(err)
	}
	assertIssue(t, issues, "external controller Deployment envoy-gateway is missing")
	assertIssue(t, issues, "Envoy AI Gateway CRD aigatewayroutes.aigateway.envoyproxy.io is missing")
}

func TestCheckAllowsFreshManagedOptionalDependencies(t *testing.T) {
	options := managedOptions()
	options.AIGatewayEnabled = true
	options.ManageEnvoyGateway = true
	options.ManageAIGateway = true
	options.ManageLWS = true
	cl := fakeClient(t, requiredPrerequisites()...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "34"}, testMatrix(), options)
	if err != nil {
		t.Fatal(err)
	}
	assertNoErrors(t, issues)
}

func TestCheckRequiresOptionalCRDsBeforeUpgrade(t *testing.T) {
	options := managedOptions()
	options.IsUpgrade = true
	options.AIGatewayEnabled = true
	options.ManageEnvoyGateway = true
	options.ManageAIGateway = true
	options.ManageLWS = true
	cl := fakeClient(t, requiredPrerequisites()...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "34"}, testMatrix(), options)
	if err != nil {
		t.Fatal(err)
	}
	assertIssue(t, issues, "Envoy Gateway CRD gateways.gateway.networking.k8s.io is missing")
	assertIssue(t, issues, "LWS CRD leaderworkersets.leaderworkerset.x-k8s.io is missing")
}

func TestCheckBlocksForeignCertManagerWhenBundled(t *testing.T) {
	objects := requiredPrerequisites()
	options := managedOptions()
	options.ManageCertManager = true
	cl := fakeClient(t, objects...)
	issues, err := Check(context.Background(), cl, staticDiscovery{major: "1", minor: "34"}, testMatrix(), options)
	if err != nil {
		t.Fatal(err)
	}
	assertIssue(t, issues, "owns the same controller")
}

func TestImageVersion(t *testing.T) {
	tests := map[string]string{
		"kserve/kserve-controller:v0.21.0":                    "v0.21.0",
		"registry.example:5000/team/controller:v1@sha256:abc": "v1",
		"registry.example/team/controller":                    "",
	}
	for input, want := range tests {
		if got := imageVersion(input); got != want {
			t.Errorf("imageVersion(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestProviderHooksDoNotForceOwnership(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, path := range []string{
		"charts/provider-kserve/templates/kserve-crds-hook.yaml",
		"charts/provider-kserve/templates/kserve-objects-hook.yaml",
	} {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "--force-conflicts") {
			t.Errorf("%s force-adopts another server-side apply manager", path)
		}
	}
}

func TestSharedObjectsHookDoesNotCompeteWithKServeSSA(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(
		"..", "..", "charts", "provider-kserve", "templates", "kserve-objects-hook.yaml",
	))
	if err != nil {
		t.Fatal(err)
	}
	hook := string(data)
	if strings.Contains(hook, "--server-side") {
		t.Fatal("shared object hook must use client-side apply because KServe defaults config fields")
	}
	if !strings.Contains(hook, "kubectl apply -f /objects/objects.yaml") {
		t.Fatal("shared object hook no longer applies the catalog")
	}
}

func TestCheckOpenEverest(t *testing.T) {
	cases := []struct {
		name    string
		objects []client.Object
		// wantError and wantWarning are substrings of an expected issue;
		// empty means no OpenEverest issue of that severity.
		wantError   string
		wantWarning string
	}{
		{
			name:      "missing CRDs",
			wantError: "required OpenEverest CRD providers.core.openeverest.io is missing",
		},
		{
			name: "missing instances CRD",
			objects: []client.Object{
				coreCRD("providers.core.openeverest.io", "2.0.0-alpha.1"),
			},
			wantError: "required OpenEverest CRD instances.core.openeverest.io is missing",
		},
		{
			name: "missing version label",
			objects: []client.Object{
				coreCRD("providers.core.openeverest.io", ""),
				coreCRD("instances.core.openeverest.io", ""),
			},
			// Core's raw CRD manifests have no label: applied without the
			// chart, core still works, so the release is only unknown.
			wantWarning: "OpenEverest release is unknown: CRD providers.core.openeverest.io has no openeverest.io/version label",
		},
		{
			name: "version mismatch",
			objects: []client.Object{
				coreCRD("providers.core.openeverest.io", "2.0.0-rc.1"),
				coreCRD("instances.core.openeverest.io", "2.0.0-rc.1"),
			},
			wantWarning: "OpenEverest 2.0.0-rc.1 is not the tested version v2.0.0-alpha.1",
		},
		{
			// Core renamed its Deployments and runs outside everest-system:
			// only the CRDs matter.
			name: "renamed core in another namespace",
			objects: []client.Object{
				coreCRD("providers.core.openeverest.io", "2.0.0-alpha.1"),
				coreCRD("instances.core.openeverest.io", "2.0.0-alpha.1"),
				deployment("platform", "openeverest-controller", "registry.example.com/oe/controller@sha256:0123"),
				deployment("platform", "openeverest-server", "registry.example.com/oe/server@sha256:4567"),
			},
		},
		{
			name: "no core Deployments at all",
			objects: []client.Object{
				coreCRD("providers.core.openeverest.io", "2.0.0-alpha.1"),
				coreCRD("instances.core.openeverest.io", "2.0.0-alpha.1"),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, err := readEnvironment(context.Background(), fakeClient(t, tc.objects...))
			if err != nil {
				t.Fatal(err)
			}
			issues := checkOpenEverest(env, testMatrix())
			var errs, warnings []Issue
			for _, issue := range issues {
				if issue.Severity == Error {
					errs = append(errs, issue)
				} else {
					warnings = append(warnings, issue)
				}
			}
			if tc.wantError == "" {
				assertNoErrors(t, errs)
			} else {
				assertError(t, errs, tc.wantError)
			}
			if tc.wantWarning == "" {
				if len(warnings) > 0 {
					t.Fatalf("unexpected warnings: %#v", warnings)
				}
			} else {
				assertIssue(t, warnings, tc.wantWarning)
			}
		})
	}
}

func requiredPrerequisites() []client.Object {
	return []client.Object{
		coreCRD("providers.core.openeverest.io", "2.0.0-alpha.1"),
		coreCRD("instances.core.openeverest.io", "2.0.0-alpha.1"),
		crd("certificates.cert-manager.io", "platform"),
		crd("certificaterequests.cert-manager.io", "platform"),
		deployment("cert-manager", "cert-manager", "quay.io/jetstack/cert-manager-controller:v1.16.2"),
	}
}

func crd(name, manager string) *unstructured.Unstructured {
	object := &unstructured.Unstructured{}
	object.SetAPIVersion("apiextensions.k8s.io/v1")
	object.SetKind("CustomResourceDefinition")
	object.SetName(name)
	object.SetManagedFields([]metav1.ManagedFieldsEntry{{
		Manager:    manager,
		Operation:  metav1.ManagedFieldsOperationApply,
		APIVersion: "apiextensions.k8s.io/v1",
		FieldsType: "FieldsV1",
		FieldsV1:   metav1.NewFieldsV1(`{"f:metadata":{}}`),
	}})
	return object
}

// coreCRD is a CRD as core's chart installs it, labelled with the release.
func coreCRD(name, release string) *unstructured.Unstructured {
	object := crd(name, "helm")
	if release != "" {
		object.SetLabels(map[string]string{"openeverest.io/version": release})
	}
	return object
}

func deployment(namespace, name, image string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "controller", Image: image}},
				},
			},
		},
	}
}

func fakeClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

func managedOptions() Options {
	return Options{
		ReleaseName:                         "provider-kserve",
		ReleaseNamespace:                    "default",
		ManageKServeCRDs:                    true,
		ManageInferenceServiceController:    true,
		ManageLLMInferenceServiceController: true,
	}
}

func testMatrix() Matrix {
	var matrix Matrix
	matrix.Current.OpenEverest = "v2.0.0-alpha.1"
	matrix.Current.Kubernetes.Minimum = "1.32"
	matrix.Current.Kubernetes.Maximum = "1.36"
	matrix.Current.KServe.Chart = "v0.21.0"
	matrix.Current.Dependencies = []struct {
		Name            string `json:"name"`
		Version         string `json:"version"`
		ChartDependency string `json:"chartDependency"`
		Tested          bool   `json:"tested"`
	}{
		{ChartDependency: "cert-manager", Version: "v1.16.2"},
		{ChartDependency: "gateway-helm", Version: "v1.9.2"},
		{ChartDependency: "ai-gateway-helm", Version: "v1.2.0"},
		{ChartDependency: "lws", Version: "0.8.0"},
	}
	return matrix
}

func assertNoErrors(t *testing.T, issues []Issue) {
	t.Helper()
	for _, issue := range issues {
		if issue.Severity == Error {
			t.Fatal(issue.Message)
		}
	}
}

func assertIssue(t *testing.T, issues []Issue, contains string) {
	t.Helper()
	for _, issue := range issues {
		if strings.Contains(issue.Message, contains) {
			return
		}
	}
	t.Fatalf("no issue contains %q: %#v", contains, issues)
}

func assertError(t *testing.T, issues []Issue, contains string) {
	t.Helper()
	for _, issue := range issues {
		if issue.Severity == Error && strings.Contains(issue.Message, contains) {
			return
		}
	}
	t.Fatalf("no error contains %q: %#v", contains, issues)
}
