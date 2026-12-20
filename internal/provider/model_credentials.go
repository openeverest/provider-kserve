package provider

import (
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/internal/common"
)

const storageSecretNameAnnotation = "serving.kserve.io/secretName"

func validateLLMCredentialFields(params components.VllmCustomSpec, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	errs = append(errs, validateCredentialFieldNames(params.Credentials, path.Child("credentials"))...)
	if params.Credentials != nil && params.Credentials.SecretName != "" &&
		params.ImagePullSecret != "" && params.Credentials.SecretName != params.ImagePullSecret &&
		isOCIModel(params.ModelURI) {
		errs = append(errs, field.Invalid(path.Child("credentials", "secretName"), params.Credentials.SecretName,
			"conflicts with imagePullSecret; use one Secret for the OCI model"))
	}
	return errs
}

func validatePredictorCredentialFields(params components.ModelServerCustomSpec, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	errs = append(errs, validateCredentialFieldNames(params.Credentials, path.Child("credentials"))...)
	if params.Credentials == nil {
		return errs
	}
	if params.UsesCustomContainer() && params.Credentials.SecretName != "" {
		errs = append(errs, field.Forbidden(path.Child("credentials", "secretName"),
			"custom container images keep using imagePullSecret; a KServe model runtime is required for storage credentials"))
	}
	if params.Credentials.ServiceAccountName != "" && params.ServiceAccountName != "" &&
		params.Credentials.ServiceAccountName != params.ServiceAccountName {
		errs = append(errs, field.Invalid(path.Child("credentials", "serviceAccountName"), params.Credentials.ServiceAccountName,
			"conflicts with legacy serviceAccountName"))
	}
	if params.Credentials.SecretName != "" && params.ImagePullSecret != "" &&
		params.Credentials.SecretName != params.ImagePullSecret && isOCIModel(params.StorageURI) {
		errs = append(errs, field.Invalid(path.Child("credentials", "secretName"), params.Credentials.SecretName,
			"conflicts with imagePullSecret; use one Secret for the OCI model"))
	}
	return errs
}

func validateCredentialFieldNames(ref *components.ModelCredentialsRef, path *field.Path) field.ErrorList {
	if ref == nil {
		return nil
	}
	var errs field.ErrorList
	for name, value := range map[string]string{
		"secretName": ref.SecretName, "serviceAccountName": ref.ServiceAccountName,
	} {
		if value == "" {
			continue
		}
		if msgs := validation.IsDNS1123Subdomain(value); len(msgs) > 0 {
			errs = append(errs, field.Invalid(path.Child(name), value, strings.Join(msgs, "; ")))
		}
	}
	return errs
}

func validateModelCredentials(
	c *controller.Context,
	path *field.Path,
	ref *components.ModelCredentialsRef,
	legacySecretName, legacyServiceAccount, modelURI string,
) (field.ErrorList, error) {
	secretName := credentialSecretName(ref, legacySecretName, modelURI)
	serviceAccountName := effectiveServiceAccount(ref, legacyServiceAccount)
	secretPath := path.Child("credentials", "secretName")
	if (ref == nil || ref.SecretName == "") && legacySecretName != "" && isOCIModel(modelURI) {
		secretPath = path.Child("imagePullSecret")
	}
	serviceAccountPath := path.Child("credentials", "serviceAccountName")
	if ref == nil || ref.ServiceAccountName == "" {
		serviceAccountPath = path.Child("serviceAccountName")
	}
	if secretName != "" {
		secret := &corev1.Secret{}
		if err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: c.Namespace(), Name: secretName}, secret); err != nil {
			if apierrors.IsNotFound(err) {
				return field.ErrorList{field.NotFound(secretPath, secretName)}, nil
			}
			return nil, fmt.Errorf("getting model credential Secret %q: %w", secretName, err)
		}
		if detail := validateCredentialSecret(secret, modelURI); detail != "" {
			return field.ErrorList{field.Invalid(secretPath, secretName, detail)}, nil
		}
	}
	if serviceAccountName != "" {
		serviceAccount := &corev1.ServiceAccount{}
		if err := c.Client().Get(c.Context(), client.ObjectKey{
			Namespace: c.Namespace(), Name: serviceAccountName,
		}, serviceAccount); err != nil {
			if apierrors.IsNotFound(err) {
				return field.ErrorList{field.NotFound(serviceAccountPath, serviceAccountName)}, nil
			}
			return nil, fmt.Errorf("getting model credential ServiceAccount %q: %w", serviceAccountName, err)
		}
		if errs, err := validateCredentialServiceAccount(c, serviceAccountPath, serviceAccount, modelURI, secretName != ""); err != nil {
			return nil, err
		} else if len(errs) > 0 {
			return errs, nil
		}
	}
	return nil, nil
}

func validateCredentialServiceAccount(
	c *controller.Context,
	path *field.Path,
	serviceAccount *corev1.ServiceAccount,
	modelURI string,
	hasDirectSecret bool,
) (field.ErrorList, error) {
	scheme, _, _ := strings.Cut(modelURI, "://")
	if !hasDirectSecret && scheme == "hf" && len(serviceAccount.Secrets) == 0 {
		return field.ErrorList{field.Invalid(path, serviceAccount.Name,
			"has no Secret references for Hugging Face credentials")}, nil
	}
	secretNames := make([]string, 0, len(serviceAccount.Secrets)+len(serviceAccount.ImagePullSecrets))
	for _, ref := range serviceAccount.Secrets {
		secretNames = append(secretNames, ref.Name)
	}
	if isOCIModel(modelURI) && !hasDirectSecret {
		for _, ref := range serviceAccount.ImagePullSecrets {
			secretNames = append(secretNames, ref.Name)
		}
		if len(serviceAccount.ImagePullSecrets) == 0 {
			return field.ErrorList{field.Invalid(path, serviceAccount.Name,
				"has no imagePullSecrets for the OCI model")}, nil
		}
	}
	seen := map[string]struct{}{}
	for _, name := range secretNames {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		secret := &corev1.Secret{}
		if err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: c.Namespace(), Name: name}, secret); err != nil {
			if apierrors.IsNotFound(err) {
				return field.ErrorList{field.Invalid(path, serviceAccount.Name,
					fmt.Sprintf("references missing Secret %q", name))}, nil
			}
			return nil, fmt.Errorf("getting ServiceAccount credential Secret %q: %w", name, err)
		}
		if detail := validateCredentialSecret(secret, modelURI); detail != "" {
			return field.ErrorList{field.Invalid(path, serviceAccount.Name,
				fmt.Sprintf("references invalid Secret %q: %s", name, detail))}, nil
		}
	}
	return nil, nil
}

func credentialSecretName(ref *components.ModelCredentialsRef, legacyImagePullSecret, modelURI string) string {
	if ref != nil && ref.SecretName != "" {
		return ref.SecretName
	}
	if isOCIModel(modelURI) && legacyImagePullSecret != "" {
		return legacyImagePullSecret
	}
	if strings.HasPrefix(modelURI, "hf://") && common.HFTokenSecretName() != "" {
		return common.HFTokenSecretName()
	}
	return ""
}

func effectiveServiceAccount(ref *components.ModelCredentialsRef, legacy string) string {
	if ref != nil && ref.ServiceAccountName != "" {
		return ref.ServiceAccountName
	}
	return legacy
}

func effectiveRegistrySecret(ref *components.ModelCredentialsRef, legacy, modelURI string) string {
	if isOCIModel(modelURI) && ref != nil && ref.SecretName != "" {
		return ref.SecretName
	}
	return legacy
}

func validateCredentialSecret(secret *corev1.Secret, modelURI string) string {
	scheme, _, _ := strings.Cut(modelURI, "://")
	switch scheme {
	case "hf":
		return requireSecretData(secret, "HF_TOKEN")
	case "s3":
		return requireSecretData(secret, "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY")
	case "gs":
		detail := requireSecretData(secret, "gcloud-application-credentials.json")
		if detail == "" && !json.Valid(secret.Data["gcloud-application-credentials.json"]) {
			return `key "gcloud-application-credentials.json" must contain valid JSON`
		}
		return detail
	case ociScheme, ociNativeScheme:
		if secret.Type != corev1.SecretTypeDockerConfigJson {
			return fmt.Sprintf("has type %q, want %q", secret.Type, corev1.SecretTypeDockerConfigJson)
		}
		detail := requireSecretData(secret, corev1.DockerConfigJsonKey)
		if detail != "" {
			return detail
		}
		var config map[string]any
		if err := json.Unmarshal(secret.Data[corev1.DockerConfigJsonKey], &config); err != nil {
			return fmt.Sprintf("%q must contain a valid docker config: %v", corev1.DockerConfigJsonKey, err)
		}
		return ""
	default:
		return "is not supported for the selected model URI scheme"
	}
}

func requireSecretData(secret *corev1.Secret, keys ...string) string {
	for _, key := range keys {
		if len(secret.Data[key]) == 0 {
			return fmt.Sprintf("is missing non-empty data key %q", key)
		}
	}
	return ""
}

func isOCIModel(uri string) bool {
	scheme, _, _ := strings.Cut(uri, "://")
	return scheme == ociScheme || scheme == ociNativeScheme
}

func applyStorageCredentialAnnotation(obj client.Object, ref *components.ModelCredentialsRef, modelURI string) {
	if ref == nil || ref.SecretName == "" || isOCIModel(modelURI) {
		return
	}
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[storageSecretNameAnnotation] = ref.SecretName
	obj.SetAnnotations(annotations)
}

func usesGlobalHFSecret(ref *components.ModelCredentialsRef, legacyServiceAccount, modelURI string) bool {
	return strings.HasPrefix(modelURI, "hf://") &&
		common.HFTokenSecretName() != "" &&
		(ref == nil || ref.SecretName == "") &&
		effectiveServiceAccount(ref, legacyServiceAccount) == ""
}
