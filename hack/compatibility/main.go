package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

type compatibilityMatrix struct {
	SchemaVersion         int           `json:"schemaVersion"`
	Status                string        `json:"status"`
	CurrentProviderSeries string        `json:"currentProviderSeries"`
	SupportPolicy         supportPolicy `json:"supportPolicy"`
	Current               current       `json:"current"`
	Releases              []release     `json:"releases"`
}

type supportPolicy struct {
	Summary               string `json:"summary"`
	PreGA                 string `json:"preGA"`
	PostGA                string `json:"postGA"`
	TestedVersusSupported string `json:"testedVersusSupported"`
}

type current struct {
	ProviderSeries string       `json:"providerSeries"`
	OpenEverest    string       `json:"openEverest"`
	ProviderSDK    string       `json:"providerSDK"`
	Kubernetes     kubernetes   `json:"kubernetes"`
	KServe         kserve       `json:"kserve"`
	Dependencies   []dependency `json:"dependencies"`
}

type kubernetes struct {
	Minimum string `json:"minimum"`
	Maximum string `json:"maximum"`
	Notes   string `json:"notes"`
}

type kserve struct {
	APIModule       string `json:"apiModule"`
	APIModuleNote   string `json:"apiModuleNote"`
	Chart           string `json:"chart"`
	ControllerImage string `json:"controllerImage"`
	DefaultBundle   string `json:"defaultBundle"`
	GPURuntimeImage string `json:"gpuRuntimeImage"`
	CPURuntimeImage string `json:"cpuRuntimeImage"`
}

type dependency struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	ChartDependency string `json:"chartDependency"`
	Ownership       string `json:"ownership"`
	Tested          bool   `json:"tested"`
	Notes           string `json:"notes"`
}

type release struct {
	Provider    string `json:"provider"`
	OpenEverest string `json:"openEverest"`
	KServe      string `json:"kserve"`
	Kubernetes  string `json:"kubernetes"`
	Status      string `json:"status"`
	Notes       string `json:"notes"`
}

type chartFile struct {
	Version      string `json:"version"`
	Dependencies []struct {
		Name    string `json:"name"`
		Alias   string `json:"alias"`
		Version string `json:"version"`
	} `json:"dependencies"`
}

type valuesFile struct {
	KServeResources struct {
		KServe struct {
			Version string `json:"version"`
		} `json:"kserve"`
	} `json:"kserveResources"`
	KServeLLMResources struct {
		KServe struct {
			Version string `json:"version"`
		} `json:"kserve"`
	} `json:"kserveLlmisvcResources"`
	CPUProfile struct {
		Image string `json:"image"`
	} `json:"cpuProfile"`
	LLMPresets struct {
		Image string `json:"image"`
	} `json:"llmPresets"`
}

type versionsFile struct {
	DefaultVersion string `json:"defaultVersion"`
	ComponentTypes map[string]struct {
		DefaultVersion string `json:"defaultVersion"`
		Versions       []struct {
			Version string `json:"version"`
			Image   string `json:"image"`
		} `json:"versions"`
	} `json:"componentTypes"`
}

func main() {
	root := flag.String("root", ".", "repository root")
	render := flag.Bool("render", false, "render the generated Markdown document")
	flag.Parse()

	matrix, err := loadMatrix(*root)
	if err != nil {
		fail(err)
	}
	if *render {
		fmt.Print(renderMarkdown(matrix))
		return
	}
	if err := checkRepository(*root, matrix); err != nil {
		fail(err)
	}
	fmt.Println("compatibility matrix matches the repository pins")
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func loadMatrix(root string) (compatibilityMatrix, error) {
	var matrix compatibilityMatrix
	data, err := os.ReadFile(filepath.Join(root, "compatibility.json"))
	if err != nil {
		return matrix, fmt.Errorf("read compatibility.json: %w", err)
	}
	if err := json.Unmarshal(data, &matrix); err != nil {
		return matrix, fmt.Errorf("decode compatibility.json: %w", err)
	}
	return matrix, nil
}

func checkRepository(root string, matrix compatibilityMatrix) error {
	var problems []string
	if matrix.SchemaVersion != 1 {
		problems = append(problems, fmt.Sprintf("schemaVersion is %d, want 1", matrix.SchemaVersion))
	}
	if matrix.Current.ProviderSeries != matrix.CurrentProviderSeries {
		problems = append(problems, fmt.Sprintf(
			"currentProviderSeries %q differs from current.providerSeries %q",
			matrix.CurrentProviderSeries, matrix.Current.ProviderSeries,
		))
	}
	series := strings.TrimSuffix(matrix.Current.ProviderSeries, ".x")
	chart := readYAML[chartFile](filepath.Join(root, "charts/provider-kserve/Chart.yaml"), &problems)
	if !strings.HasPrefix(chart.Version, series+".") {
		problems = append(problems, fmt.Sprintf(
			"chart version %q does not belong to provider series %q",
			chart.Version, matrix.Current.ProviderSeries,
		))
	}

	chartVersions := make(map[string]string, len(chart.Dependencies))
	for _, dep := range chart.Dependencies {
		chartVersions[dep.Name] = dep.Version
	}
	for _, dep := range matrix.Current.Dependencies {
		if dep.ChartDependency == "" {
			continue
		}
		actual, ok := chartVersions[dep.ChartDependency]
		if !ok {
			problems = append(problems, fmt.Sprintf(
				"Chart.yaml is missing dependency %q (%s)", dep.ChartDependency, dep.Name,
			))
			continue
		}
		if actual != dep.Version {
			problems = append(problems, fmt.Sprintf(
				"%s chart dependency %q is %q, want %q",
				dep.Name, dep.ChartDependency, actual, dep.Version,
			))
		}
	}

	values := readYAML[valuesFile](filepath.Join(root, "charts/provider-kserve/values.yaml"), &problems)
	checkEqual(&problems, "kserveResources.kserve.version", values.KServeResources.KServe.Version, matrix.Current.KServe.Chart)
	checkEqual(&problems, "kserveLlmisvcResources.kserve.version", values.KServeLLMResources.KServe.Version, matrix.Current.KServe.Chart)
	checkEqual(&problems, "llmPresets.image", values.LLMPresets.Image, matrix.Current.KServe.GPURuntimeImage)
	checkEqual(&problems, "cpuProfile.image", values.CPUProfile.Image, matrix.Current.KServe.CPURuntimeImage)

	modules, err := moduleVersions(filepath.Join(root, "go.mod"))
	if err != nil {
		return err
	}
	checkModule(&problems, modules, "github.com/openeverest/openeverest/api/v2", matrix.Current.OpenEverest)
	checkModule(&problems, modules, "github.com/openeverest/openeverest/provider-sdk/v2", matrix.Current.OpenEverest)
	checkModule(&problems, modules, "github.com/kserve/kserve", matrix.Current.KServe.APIModule)

	catalog := readYAML[versionsFile](filepath.Join(root, "definition/versions.yaml"), &problems)
	checkEqual(&problems, "definition/versions.yaml default bundle", catalog.DefaultVersion, matrix.Current.KServe.DefaultBundle)
	checkComponentImage(&problems, "vllm", catalog, matrix.Current.KServe.GPURuntimeImage)
	checkComponentImage(&problems, "modelServer", catalog, "kserve/kserve-controller:"+matrix.Current.KServe.ControllerImage)

	checkContains(&problems,
		filepath.Join(root, "charts/provider-kserve/files/kserve/clusterstoragecontainer.yaml"),
		"image: kserve/storage-initializer:"+matrix.Current.KServe.ControllerImage,
	)
	checkVendoredKServeImages(&problems,
		filepath.Join(root, "charts/provider-kserve/files/kserve/clusterservingruntimes.yaml"),
		matrix.Current.KServe.ControllerImage,
	)
	// _kserve-objects.tpl replaces this image; adjust it there if KServe moves on.
	checkContains(&problems,
		filepath.Join(root, "charts/provider-kserve/files/llmisvcconfigs/resources.yaml"),
		"image: ghcr.io/llm-d/llm-d-cuda:",
	)
	checkContains(&problems,
		filepath.Join(root, "test/vars.sh"),
		`KSERVE_VERSION_BUNDLE=${KSERVE_VERSION_BUNDLE:-"`+matrix.Current.KServe.DefaultBundle+`"}`,
	)
	sourceMatrix, sourceErr := os.ReadFile(filepath.Join(root, "compatibility.json"))
	chartMatrix, chartErr := os.ReadFile(filepath.Join(root, "charts/provider-kserve/files/compatibility.json"))
	if sourceErr != nil {
		problems = append(problems, fmt.Sprintf("read compatibility.json: %v", sourceErr))
	}
	if chartErr != nil {
		problems = append(problems, fmt.Sprintf("read chart compatibility.json: %v", chartErr))
	}
	if sourceErr == nil && chartErr == nil && !bytes.Equal(sourceMatrix, chartMatrix) {
		problems = append(problems, "chart compatibility.json is stale; run make sync-compatibility")
	}

	currentFound := false
	for _, release := range matrix.Releases {
		if release.Provider == matrix.Current.ProviderSeries {
			currentFound = true
			checkEqual(&problems, "current release OpenEverest", release.OpenEverest,
				strings.TrimPrefix(matrix.Current.OpenEverest, "v"))
			checkEqual(&problems, "current release KServe", release.KServe, matrix.Current.KServe.Chart)
		}
	}
	if !currentFound {
		problems = append(problems, fmt.Sprintf(
			"release history does not contain current provider series %q", matrix.Current.ProviderSeries,
		))
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return errors.New("compatibility drift:\n- " + strings.Join(problems, "\n- "))
	}
	return nil
}

func readYAML[T any](path string, problems *[]string) T {
	var out T
	data, err := os.ReadFile(path)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("read %s: %v", path, err))
		return out
	}
	if err := yaml.Unmarshal(data, &out); err != nil {
		*problems = append(*problems, fmt.Sprintf("decode %s: %v", path, err))
	}
	return out
}

func moduleVersions(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read go.mod: %w", err)
	}
	defer func() {
		_ = f.Close()
	}()

	versions := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && strings.HasPrefix(fields[0], "github.com/") {
			versions[fields[0]] = fields[1]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan go.mod: %w", err)
	}
	return versions, nil
}

func checkModule(problems *[]string, modules map[string]string, module, want string) {
	actual, ok := modules[module]
	if !ok {
		*problems = append(*problems, fmt.Sprintf("go.mod is missing module %q", module))
		return
	}
	checkEqual(problems, "go.mod "+module, actual, want)
}

func checkComponentImage(problems *[]string, name string, versions versionsFile, image string) {
	component, ok := versions.ComponentTypes[name]
	if !ok {
		*problems = append(*problems, fmt.Sprintf("definition/versions.yaml is missing component type %q", name))
		return
	}
	found := false
	for _, version := range component.Versions {
		if version.Version == component.DefaultVersion {
			found = true
			checkEqual(problems, "componentTypes."+name+" image", version.Image, image)
		}
	}
	if !found {
		*problems = append(*problems, fmt.Sprintf(
			"componentTypes.%s defaultVersion %q is not in its version list",
			name, component.DefaultVersion,
		))
	}
}

func checkContains(problems *[]string, path, want string) {
	data, err := os.ReadFile(path)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("read %s: %v", path, err))
		return
	}
	if !strings.Contains(string(data), want) {
		*problems = append(*problems, fmt.Sprintf("%s does not contain %q", path, want))
	}
}

func checkVendoredKServeImages(problems *[]string, path, version string) {
	data, err := os.ReadFile(path)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("read %s: %v", path, err))
		return
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	found := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "image: kserve/") {
			continue
		}
		found = true
		image := strings.TrimSpace(strings.TrimPrefix(line, "image:"))
		imageVersion := image[strings.LastIndex(image, ":")+1:]
		if strings.TrimSuffix(imageVersion, "-gpu") != version {
			*problems = append(*problems, fmt.Sprintf("%s image %q does not use %s", path, image, version))
		}
	}
	if err := scanner.Err(); err != nil {
		*problems = append(*problems, fmt.Sprintf("scan %s: %v", path, err))
	}
	if !found {
		*problems = append(*problems, fmt.Sprintf("%s contains no KServe-owned images", path))
	}
}

func checkEqual(problems *[]string, name, actual, want string) {
	if actual != want {
		*problems = append(*problems, fmt.Sprintf("%s is %q, want %q", name, actual, want))
	}
}

func renderMarkdown(matrix compatibilityMatrix) string {
	var b strings.Builder
	b.WriteString("# Compatibility\n\n")
	b.WriteString("<!-- This file is generated from compatibility.json. Do not edit directly. -->\n\n")
	b.WriteString("> [!WARNING]\n")
	b.WriteString("> This provider is **" + matrix.Status + "**. " + matrix.SupportPolicy.Summary + "\n\n")
	b.WriteString("This document defines version compatibility. See [dependency ownership and installation modes](dependency-ownership.md) " +
		"for controller sharing, upgrade ownership, uninstall behavior, and air-gapped delivery.\n\n")

	b.WriteString("## Current baseline\n\n")
	b.WriteString("| Component | Version or range | Status |\n")
	b.WriteString("|---|---|---|\n")
	b.WriteString("| provider-kserve | `" + matrix.Current.ProviderSeries + "` | " + matrix.Status + " |\n")
	b.WriteString("| OpenEverest | `" + matrix.Current.OpenEverest + "` | exact provider pin |\n")
	b.WriteString("| provider-sdk | `" + matrix.Current.ProviderSDK + "` | exact provider pin |\n")
	b.WriteString("| KServe API module | `" + matrix.Current.KServe.APIModule + "` | exact provider pin |\n")
	b.WriteString("| KServe charts/controllers | `" + matrix.Current.KServe.Chart + "` | exact chart pin |\n")
	_, _ = fmt.Fprintf(&b, "| Kubernetes | `%s` – `%s` | supported range; patch-level CI pin pending |\n",
		matrix.Current.Kubernetes.Minimum, matrix.Current.Kubernetes.Maximum)
	b.WriteString("| KServe default bundle | `" + matrix.Current.KServe.DefaultBundle + "` | advertised in the Provider spec |\n")
	b.WriteString("| LLM GPU runtime | `" + matrix.Current.KServe.GPURuntimeImage + "` | default GPU image |\n")
	b.WriteString("| LLM CPU runtime | `" + matrix.Current.KServe.CPURuntimeImage + "` | optional CPU profile |\n\n")
	b.WriteString(matrix.Current.Kubernetes.Notes + "\n\n")
	b.WriteString(matrix.Current.KServe.APIModuleNote + "\n\n")

	b.WriteString("## Dependencies and test coverage\n\n")
	b.WriteString("| Dependency | Version | Ownership | Tested by provider-kserve? | Notes |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, dep := range matrix.Current.Dependencies {
		tested := "No"
		if dep.Tested {
			tested = "Yes"
		}
		_, _ = fmt.Fprintf(&b, "| %s | `%s` | %s | %s | %s |\n",
			escapeCell(dep.Name), escapeCode(dep.Version), escapeCell(dep.Ownership), tested,
			escapeCell(dep.Notes))
	}
	b.WriteString("\n")
	b.WriteString(matrix.SupportPolicy.TestedVersusSupported + " Optional dependencies that are not " +
		"marked tested may be supported by the upstream projects but are not production claims from this repository.\n\n")

	b.WriteString("## Release history\n\n")
	b.WriteString("| provider-kserve | OpenEverest | KServe | Kubernetes | Status |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, release := range matrix.Releases {
		_, _ = fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | %s |\n",
			escapeCode(release.Provider), escapeCode(release.OpenEverest), escapeCode(release.KServe),
			escapeCode(release.Kubernetes), release.Status)
	}
	b.WriteString("\n")
	for _, release := range matrix.Releases {
		if release.Notes != "" {
			b.WriteString("- **" + release.Provider + ":** " + release.Notes + "\n")
		}
	}

	b.WriteString("\n## Support policy\n\n")
	b.WriteString("- **Before GA:** " + matrix.SupportPolicy.PreGA + "\n")
	b.WriteString("- **After GA:** " + matrix.SupportPolicy.PostGA + "\n")
	b.WriteString("- **Upgrade policy:** no cross-release upgrade path is implied by a successful install. " +
		"Use a tested upgrade path once one is published.\n\n")

	b.WriteString("## Maintaining this matrix\n\n")
	b.WriteString("`compatibility.json` is the source of truth. When a dependency changes:\n\n")
	b.WriteString("1. Update the pin in its owning file and the matching matrix entry.\n")
	b.WriteString("2. Run `make generate` to render this document.\n")
	b.WriteString("3. Run `make verify-compatibility` or `make test` to check repository pins.\n")
	b.WriteString("4. Update the tested flag only when repeatable CI or release evidence covers the combination.\n")
	return b.String()
}

func escapeCell(value string) string {
	return strings.ReplaceAll(value, "|", `\|`)
}

func escapeCode(value string) string {
	return strings.ReplaceAll(value, "`", "\\`")
}
