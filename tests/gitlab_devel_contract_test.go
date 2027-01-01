// SPDX-License-Identifier: MIT
package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestGitLabDevelBuildAndReleaseCoverAllSupportedArtifacts(t *testing.T) {
	data, err := os.ReadFile("../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var pipeline map[string]any
	if err := yaml.Unmarshal(data, &pipeline); err != nil {
		t.Fatalf("parse GitLab pipeline: %v", err)
	}
	if strings.Contains(string(data), ".ci-tmp") {
		t.Fatal("GitLab pipeline references a workspace-local temporary directory")
	}
	variables := workflowMap(t, pipeline["variables"])
	if _, exists := variables["TMPDIR"]; exists {
		t.Fatal("GitLab pipeline overrides TMPDIR inside the checkout")
	}
	projectName, ok := variables["PROJECT_NAME"].(string)
	if !ok || projectName == "" {
		t.Fatal("PROJECT_NAME is missing from GitLab pipeline variables")
	}
	build := workflowMap(t, pipeline["build:devel"])
	script := strings.Join(workflowStrings(t, build["script"]), "\n")
	afterScript := strings.Join(workflowStrings(t, build["after_script"]), "\n")
	if !strings.Contains(afterScript, `"$PROJECT_TMP_DIR/go/release/${PROJECT_NAME}-"*`) {
		t.Fatal("devel build does not stage all generated project artifacts")
	}
	if !workflowContains(t, workflowMap(t, build["artifacts"])["paths"], "binaries/${PROJECT_NAME}-*") {
		t.Fatal("devel build artifact paths do not include all project binaries")
	}

	expected := gitLabPlatformArtifactNames(projectName)
	for _, artifact := range expected {
		if !strings.Contains(script, "${PROJECT_NAME}-"+strings.TrimPrefix(artifact, projectName+"-")) {
			t.Errorf("devel build command is missing %s", artifact)
		}
	}

	release := workflowMap(t, pipeline["release:devel"])
	links := workflowMap(t, workflowMap(t, release["release"])["assets"])["links"]
	for _, artifact := range expected {
		assetName := "${PROJECT_NAME}" + strings.TrimPrefix(artifact, projectName)
		if !workflowLinkExists(t, links, assetName) {
			t.Errorf("devel release is missing an asset link for %s", artifact)
		}
	}
}

func TestCIWorkflowsCancelOlderRunsForTheSameRef(t *testing.T) {
	data, err := os.ReadFile("../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var pipeline map[string]any
	if err := yaml.Unmarshal(data, &pipeline); err != nil {
		t.Fatalf("parse GitLab pipeline: %v", err)
	}
	workflow := workflowMap(t, pipeline["workflow"])
	autoCancel := workflowMap(t, workflow["auto_cancel"])
	if got, ok := autoCancel["on_new_commit"].(string); !ok || got != "all" {
		t.Errorf("GitLab same-ref auto-cancel = %v, want all", autoCancel["on_new_commit"])
	}

	jenkins, err := os.ReadFile("../Jenkinsfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(jenkins), "disableConcurrentBuilds(abortPrevious: true)") {
		t.Error("Jenkins does not abort the previous build for the same multibranch job")
	}
}

func TestDatabaseCompatibilityRunsQuarterlyOnScheduledProviders(t *testing.T) {
	const quarterlyCron = "0 6 1 1,4,7,10 *"
	for _, provider := range []string{"github", "gitea", "forgejo"} {
		path := "../." + provider + "/workflows/ci.yml"
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		workflow := string(data)
		if !strings.Contains(workflow, "cron: '"+quarterlyCron+"'") {
			t.Errorf("%s does not schedule database compatibility quarterly", path)
		}
		if !strings.Contains(workflow, "github.event.schedule == '"+quarterlyCron+"'") {
			t.Errorf("%s database compatibility job is not restricted to its quarterly schedule", path)
		}
	}

	gitlab, err := os.ReadFile("../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	gitlabText := string(gitlab)
	if !strings.Contains(gitlabText, `SCHEDULE_TARGET == "database"`) || !strings.Contains(gitlabText, `SCHEDULE_TARGET=database`) {
		t.Fatal("GitLab database compatibility job is not isolated to its quarterly schedule target")
	}

	jenkins, err := os.ReadFile("../Jenkinsfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(jenkins), "0 5 1 1,4,7,10 *") || !strings.Contains(string(jenkins), "expression { isQuarterlyDatabaseBuild() }") {
		t.Fatal("Jenkins database compatibility stage is not restricted to quarterly scheduling")
	}
}

func TestJenkinsOptionalThirdPartyRegistryReceivesDockerTags(t *testing.T) {
	data, err := os.ReadFile("../Jenkinsfile")
	if err != nil {
		t.Fatal(err)
	}
	jenkins := string(data)
	for _, required := range []string{
		"if (env.DOCKER_USERNAME)",
		"withCredentials([string(credentialsId: 'DOCKER_TOKEN', variable: 'DOCKER_TOKEN')])",
		`DOCKER_CONFIG="\$RUN_DIR/docker-config-standard"`,
		`DOCKER_CONFIG="\$RUN_DIR/docker-config-devel"`,
		`trap 'docker logout "\${DOCKER_REGISTRY:-docker.io}" >/dev/null 2>&1 || true; rm -r -- "\$DOCKER_CONFIG"' EXIT`,
		`printf '%s' "\$DOCKER_TOKEN" | docker login`,
		`"\${DOCKER_REGISTRY:-docker.io}"`,
		`\${DOCKER_ORG:-\$DOCKER_USERNAME}`,
	} {
		if !strings.Contains(jenkins, required) {
			t.Errorf("Jenkins optional third-party registry publishing is missing %q", required)
		}
	}
	if got := strings.Count(jenkins, "docker buildx imagetools create -t"); got != 2 {
		t.Errorf("Jenkins third-party registry tag-copy commands = %d, want standard and devel", got)
	}
	standardStart := strings.Index(jenkins, "stage('Docker')")
	develStart := strings.Index(jenkins, "stage('Docker: Devel')")
	if standardStart < 0 || develStart <= standardStart {
		t.Fatal("Jenkins standard and devel Docker stages were not found in order")
	}
	standard := jenkins[standardStart:develStart]
	devel := jenkins[develStart:]
	if !strings.Contains(standard, "for ref in ${tags}") {
		t.Error("Jenkins standard image publishing does not copy every generated tag")
	}
	if !strings.Contains(devel, `"${REGISTRY}:devel"`) {
		t.Error("Jenkins devel image publishing does not copy the devel tag")
	}
}

func TestOCIImageDocumentationMetadataUsesCanonicalDocsURL(t *testing.T) {
	checks := []struct {
		path  string
		value string
		want  int
	}{
		{"../.github/workflows/docker.yml", "vars.DOCS_URL || format('{0}/{1}/tree/main/docs', github.server_url, github.repository)", 6},
		{"../.gitea/workflows/docker.yml", "vars.DOCS_URL || format('{0}/{1}/src/branch/main/docs', github.server_url, github.repository)", 4},
		{"../.forgejo/workflows/docker.yml", "vars.DOCS_URL || format('{0}/{1}/src/branch/main/docs', github.server_url, github.repository)", 4},
		{"../.gitlab-ci.yml", "${DOCS_URL:-${CI_PROJECT_URL}/-/tree/main/docs}", 4},
		{"../Jenkinsfile", "org.opencontainers.image.documentation=${DOCS_URL}", 4},
		{"../Makefile", "org.opencontainers.image.documentation=$(DOCS_URL)", 2},
	}
	for _, check := range checks {
		data, err := os.ReadFile(check.path)
		if err != nil {
			t.Fatalf("read %s: %v", check.path, err)
		}
		if got := strings.Count(string(data), check.value); got != check.want {
			t.Errorf("%s canonical docs metadata count = %d, want %d", check.path, got, check.want)
		}
	}

	jenkins, err := os.ReadFile("../Jenkinsfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(jenkins), "DOCS_URL = 'https://vidveil.readthedocs.io/'") {
		t.Fatal("Jenkins DOCS_URL does not match the answering canonical documentation host")
	}
	makefile, err := os.ReadFile("../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(makefile), "DOCS_URL ?= https://vidveil.readthedocs.io/") {
		t.Fatal("Makefile DOCS_URL does not default to the answering canonical documentation host")
	}
}

func TestGiteaAndForgejoWorkflowsUseSharedGitHubCompatibilityNames(t *testing.T) {
	for _, provider := range []string{"gitea", "forgejo"} {
		directory := "../." + provider + "/workflows"
		files, err := os.ReadDir(directory)
		if err != nil {
			t.Fatalf("read %s workflows: %v", provider, err)
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".yml") {
				continue
			}
			path := filepath.Join(directory, file.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			workflow := string(data)
			for _, forbidden := range []string{
				"${{ gitea.", "${{ forgejo.", "${{ forge.",
				"$GITEA_ENV", "$FORGEJO_ENV", "$GITEA_OUTPUT", "$FORGEJO_OUTPUT",
				"$GITEA_REF", "$FORGEJO_REF", "  GITHUB_REF: ${{ github.ref }}",
			} {
				if strings.Contains(workflow, forbidden) {
					t.Errorf("%s uses unsupported compatibility name %q", path, forbidden)
				}
			}
		}
	}
}

func TestCIReleaseArtifactsUseIgnoredBinariesDirectory(t *testing.T) {
	gitignore, err := os.ReadFile("../.gitignore")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gitignore), "\n/binaries/\n") {
		t.Fatal("binaries staging directory is not ignored")
	}

	paths := []string{
		"../Jenkinsfile",
		"../.gitlab-ci.yml",
		"../.github/workflows/beta.yml",
		"../.github/workflows/devel.yml",
		"../.github/workflows/release.yml",
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.Contains(string(data), "ci-artifacts") {
			t.Errorf("%s stages generated artifacts outside binaries/", path)
		}
	}

	jenkins, err := os.ReadFile("../Jenkinsfile")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(jenkins), "\n")
	for index := 0; index < len(lines); index++ {
		line := strings.TrimSpace(lines[index])
		if !strings.Contains(line, "docker run --rm") || strings.Contains(line, "/docker run/") {
			continue
		}
		block := line
		for strings.HasSuffix(strings.TrimSpace(lines[index]), "\\") && index+1 < len(lines) {
			index++
			block += " " + strings.TrimSpace(lines[index])
		}
		if !strings.Contains(block, "--name") {
			t.Errorf("Jenkins docker run at line %d has no disposable container name", index+1)
		}
		if !strings.Contains(block, "--no-healthcheck") {
			t.Errorf("Jenkins docker run at line %d does not disable image health checks", index+1)
		}
	}
}

func TestGitLabBetaBuildAndReleaseCoverAllSupportedArtifacts(t *testing.T) {
	data, err := os.ReadFile("../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var pipeline map[string]any
	if err := yaml.Unmarshal(data, &pipeline); err != nil {
		t.Fatalf("parse GitLab pipeline: %v", err)
	}
	if strings.Contains(string(data), ".ci-tmp") {
		t.Fatal("GitLab pipeline references a workspace-local temporary directory")
	}
	variables := workflowMap(t, pipeline["variables"])
	if _, exists := variables["TMPDIR"]; exists {
		t.Fatal("GitLab pipeline overrides TMPDIR inside the checkout")
	}
	projectName, ok := variables["PROJECT_NAME"].(string)
	if !ok || projectName == "" {
		t.Fatal("PROJECT_NAME is missing from GitLab pipeline variables")
	}
	build := workflowMap(t, pipeline["build:beta"])
	script := strings.Join(workflowStrings(t, build["script"]), "\n")
	afterScript := strings.Join(workflowStrings(t, build["after_script"]), "\n")
	if !strings.Contains(afterScript, `"$PROJECT_TMP_DIR/go/release/${PROJECT_NAME}-"*`) {
		t.Fatal("beta build does not stage all generated project artifacts")
	}
	if !workflowContains(t, workflowMap(t, build["artifacts"])["paths"], "binaries/${PROJECT_NAME}-*") {
		t.Fatal("beta build artifact paths do not include all project binaries")
	}

	expected := gitLabPlatformArtifactNames(projectName)
	for _, artifact := range expected {
		if strings.Contains(artifact, "-cli-") {
			platform := strings.TrimPrefix(artifact, projectName+"-cli-")
			osArch := strings.TrimSuffix(platform, ".exe")
			parts := strings.Split(osArch, "-")
			if len(parts) != 2 || !strings.Contains(script, "'"+parts[0]+" "+parts[1]+"'") {
				t.Errorf("beta CLI build loop is missing target %s", artifact)
			}
			continue
		}
		if !strings.Contains(script, "${PROJECT_NAME}-"+strings.TrimPrefix(artifact, projectName+"-")) {
			t.Errorf("beta build command is missing %s", artifact)
		}
	}

	release := workflowMap(t, pipeline["release:beta"])
	links := workflowMap(t, workflowMap(t, release["release"])["assets"])["links"]
	seen := make(map[string]struct{}, len(links.([]any)))
	for _, item := range links.([]any) {
		name, ok := workflowMap(t, item)["name"].(string)
		if !ok || name == "" {
			t.Fatal("beta release link is missing a name")
		}
		if _, exists := seen[name]; exists {
			t.Errorf("beta release repeats asset link %s", name)
		}
		seen[name] = struct{}{}
	}
	for _, artifact := range expected {
		assetName := "${PROJECT_NAME}" + strings.TrimPrefix(artifact, projectName)
		if !workflowLinkExists(t, links, assetName) {
			t.Errorf("beta release is missing an asset link for %s", artifact)
		}
	}
}

func gitLabPlatformArtifactNames(projectName string) []string {
	platforms := []string{
		"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64",
		"windows-amd64.exe", "windows-arm64.exe", "freebsd-amd64", "freebsd-arm64",
	}
	artifacts := make([]string, 0, len(platforms)*2)
	for _, platform := range platforms {
		artifacts = append(artifacts, projectName+"-"+platform)
	}
	for _, platform := range platforms {
		artifacts = append(artifacts, projectName+"-cli-"+platform)
	}
	return artifacts
}

func workflowMap(t *testing.T, value any) map[string]any {
	t.Helper()
	result, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("workflow value has type %T, want mapping", value)
	}
	return result
}

func workflowStrings(t *testing.T, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("workflow value has type %T, want sequence", value)
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("workflow sequence item has type %T, want string", item)
		}
		result = append(result, text)
	}
	return result
}

func workflowContains(t *testing.T, value any, expected string) bool {
	t.Helper()
	for _, item := range workflowStrings(t, value) {
		if item == expected {
			return true
		}
	}
	return false
}

func workflowLinkExists(t *testing.T, value any, expected string) bool {
	t.Helper()
	links, ok := value.([]any)
	if !ok {
		t.Fatalf("release links have type %T, want sequence", value)
	}
	for _, item := range links {
		if workflowMap(t, item)["name"] == expected {
			return true
		}
	}
	return false
}
