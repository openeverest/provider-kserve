package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func credentialSecret(name string, modelURI string) *corev1.Secret {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}}
	switch modelURI {
	case "hf://org/model":
		secret.Data = map[string][]byte{"HF_TOKEN": []byte("token")}
	case "s3://bucket/model":
		secret.Data = map[string][]byte{
			"AWS_ACCESS_KEY_ID": []byte("id"), "AWS_SECRET_ACCESS_KEY": []byte("secret"),
		}
	case "gs://bucket/model":
		secret.Data = map[string][]byte{"gcloud-application-credentials.json": []byte(`{"type":"service_account"}`)}
	default:
		secret.Type = corev1.SecretTypeDockerConfigJson
		secret.Data = map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry.example.com":{"auth":"x"}}}`)}
	}
	return secret
}

func TestValidateCredentialSecret(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		uri    string
		secret *corev1.Secret
		want   string
	}{
		{name: "hugging face", uri: "hf://org/model", secret: credentialSecret("creds", "hf://org/model")},
		{name: "s3", uri: "s3://bucket/model", secret: credentialSecret("creds", "s3://bucket/model")},
		{name: "gcs", uri: "gs://bucket/model", secret: credentialSecret("creds", "gs://bucket/model")},
		{name: "oci", uri: "oci://registry.example.com/org/model:v1", secret: credentialSecret("creds", "oci")},
		{
			name: "missing hf token", uri: "hf://org/model",
			secret: &corev1.Secret{}, want: "HF_TOKEN",
		},
		{
			name: "invalid gcs json", uri: "gs://bucket/model",
			secret: &corev1.Secret{Data: map[string][]byte{"gcloud-application-credentials.json": []byte("{")}},
			want:   "valid JSON",
		},
		{
			name: "wrong registry type", uri: "oci://registry.example.com/org/model:v1",
			secret: &corev1.Secret{Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{}`)}},
			want:   "kubernetes.io/dockerconfigjson",
		},
		{
			name: "unsupported pvc", uri: "pvc://claim/model",
			secret: &corev1.Secret{Data: map[string][]byte{"token": []byte("x")}},
			want:   "not supported",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			detail := validateCredentialSecret(tt.secret, tt.uri)
			if tt.want == "" {
				assert.Empty(t, detail)
				return
			}
			assert.Contains(t, detail, tt.want)
		})
	}
}

func TestValidateModelCredentialsReferences(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		uri     string
		ref     *components.ModelCredentialsRef
		objects []client.Object
		want    string
	}{
		{
			name: "valid secret and service account",
			ref:  &components.ModelCredentialsRef{SecretName: "hf-creds", ServiceAccountName: "model-reader"},
			objects: []client.Object{
				credentialSecret("hf-creds", "hf://org/model"),
				&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "model-reader", Namespace: "ns"}},
			},
		},
		{
			name: "missing secret",
			ref:  &components.ModelCredentialsRef{SecretName: "missing"},
			want: "Not found",
		},
		{
			name:    "invalid secret",
			ref:     &components.ModelCredentialsRef{SecretName: "hf-creds"},
			objects: []client.Object{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "hf-creds", Namespace: "ns"}}},
			want:    "HF_TOKEN",
		},
		{
			name: "missing service account",
			ref:  &components.ModelCredentialsRef{ServiceAccountName: "missing"},
			want: "Not found",
		},
		{
			name:    "hf service account without secret",
			ref:     &components.ModelCredentialsRef{ServiceAccountName: "model-reader"},
			objects: []client.Object{&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "model-reader", Namespace: "ns"}}},
			want:    "no Secret references",
		},
		{
			name: "service account references missing secret",
			ref:  &components.ModelCredentialsRef{ServiceAccountName: "model-reader"},
			objects: []client.Object{&corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Name: "model-reader", Namespace: "ns"},
				Secrets:    []corev1.ObjectReference{{Name: "missing"}},
			}},
			want: "references missing Secret",
		},
		{
			name: "s3 workload identity service account",
			uri:  "s3://bucket/model",
			ref:  &components.ModelCredentialsRef{ServiceAccountName: "model-reader"},
			objects: []client.Object{&corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Name: "model-reader", Namespace: "ns"},
			}},
		},
		{
			name: "oci service account without pull secret",
			uri:  "oci://registry.example.com/org/model:v1",
			ref:  &components.ModelCredentialsRef{ServiceAccountName: "model-reader"},
			objects: []client.Object{&corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Name: "model-reader", Namespace: "ns"},
			}},
			want: "no imagePullSecrets",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tt.objects...).Build()
			uri := tt.uri
			if uri == "" {
				uri = "hf://org/model"
			}
			instance := llmContext(t, nil, components.VllmCustomSpec{
				ModelURI: uri, Credentials: tt.ref,
			}, llm.LlmTopologyParameters{}).Instance()
			c := controller.NewContext(t.Context(), cl, instance, common.ProviderName)

			errs, err := validateModelCredentials(c, llmEnginePath.Child("parameters"), tt.ref, "", "", uri)
			require.NoError(t, err)
			if tt.want == "" {
				assert.Empty(t, errs)
				return
			}
			require.NotEmpty(t, errs)
			assert.Contains(t, errs.ToAggregate().Error(), tt.want)
		})
	}
}

func TestBuildLLMModelCredentials(t *testing.T) {
	t.Parallel()
	ref := &components.ModelCredentialsRef{
		SecretName: "hf-creds", ServiceAccountName: "model-reader",
	}
	got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{
		ModelURI: "hf://org/model", Credentials: ref,
		PipelineParallelSize: ptr.To(int32(2)), WorkerCount: ptr.To(int32(1)),
	}, llm.LlmTopologyParameters{
		EnablePrefill: true, PrefillPipelineParallelSize: ptr.To(int32(2)), PrefillWorkerCount: ptr.To(int32(1)),
	}))
	require.NoError(t, err)
	assert.Equal(t, ref.SecretName, got.Annotations[storageSecretNameAnnotation])
	require.NotNil(t, got.Spec.Template)
	for _, pod := range []*corev1.PodSpec{got.Spec.Template, got.Spec.Worker, got.Spec.Prefill.Template, got.Spec.Prefill.Worker} {
		require.NotNil(t, pod)
		assert.Equal(t, ref.ServiceAccountName, pod.ServiceAccountName)
	}
}

func TestBuildLLMOCIModelCredentials(t *testing.T) {
	t.Parallel()
	got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{
		ModelURI:    "oci://registry.example.com/org/model:v1",
		Credentials: &components.ModelCredentialsRef{SecretName: "registry-creds"},
	}, llm.LlmTopologyParameters{}))
	require.NoError(t, err)
	names := pullSecrets(got.Spec.Template)
	require.Equal(t, []string{"registry-creds"}, names)
	assert.NotContains(t, got.Annotations, storageSecretNameAnnotation)
}

func TestEnqueueModelCredentialInstances(t *testing.T) {
	t.Parallel()
	instance := llmContext(t, nil, components.VllmCustomSpec{
		ModelURI:    "hf://org/model",
		Credentials: &components.ModelCredentialsRef{SecretName: "hf-creds"},
	}, llm.LlmTopologyParameters{}).Instance()
	instance.Name = "credential-user"
	instance.Spec.ProviderRef.Name = common.ProviderName
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(instance).Build()
	p := &Provider{}
	p.SetClient(cl)

	requests := p.enqueueCredentialInstances()(t.Context(), credentialSecret("hf-creds", "hf://org/model"))
	require.Len(t, requests, 1)
	assert.Equal(t, types.NamespacedName{Namespace: "ns", Name: "credential-user"}, requests[0].NamespacedName)
}
