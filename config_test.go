package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/infracost/config/cdk"
	"github.com/infracost/config/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func Test_ConfigVersionChecking(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name:    "legacy cli version",
			content: "version: 0.1\nprojects:\n  - path: .",
		},
		{
			name:    "legacy service version",
			content: "version: 0.2\nprojects:\n  - path: .",
		},
		{
			name:    "current version",
			content: "version: 0.3\nprojects:\n  - path: .",
		},
		{
			name:    "missing version defaults to 0.2",
			content: "projects:\n  - path: .",
		},
		{
			name:    "invalid version",
			content: "version: 0.4\nprojects:\n  - path: .",
			wantErr: "invalid config YAML: unsupported config file version: 0.4",
		},
		{
			name:    "missing project path",
			content: "version: 0.3\nprojects:\n  - name: test",
			wantErr: "project with name \"test\" has no path",
		},
		{
			name:    "absolute project path",
			content: "version: 0.3\nprojects:\n  - path: /etc/secrets",
			wantErr: `project path "/etc/secrets" must be relative, not an absolute directory`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parseConfigFile([]byte(tt.content), nil, "")
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, cfg)
			assert.Equal(t, CurrentVersion, cfg.Version)
		})
	}
}

func Test_ConfigProjectPathConfinement(t *testing.T) {
	// baseDir is the repo root that project paths are confined to. An adjacent
	// directory outside it, plus an in-repo symlink pointing at that outside
	// directory, let us exercise both lexical (../) and symlink-based escapes.
	root := t.TempDir()
	baseDir := filepath.Join(root, "repo")
	outside := filepath.Join(root, "outside")
	require.NoError(t, os.MkdirAll(filepath.Join(baseDir, "infra"), 0o755))
	require.NoError(t, os.MkdirAll(outside, 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(baseDir, "escape")))

	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{
			name: "relative path within base is allowed",
			path: "infra",
		},
		{
			name: "current directory is allowed",
			path: ".",
		},
		{
			name:    "parent traversal escapes base",
			path:    "../outside",
			wantErr: `project path "../outside" is outside the allowed directory`,
		},
		{
			name:    "nested parent traversal escapes base",
			path:    "infra/../../outside",
			wantErr: `project path "infra/../../outside" is outside the allowed directory`,
		},
		{
			name:    "symlink escaping base is rejected",
			path:    "escape",
			wantErr: `project path "escape" is outside the allowed directory`,
		},
		{
			// Absolute paths are rejected outright, even when they point inside
			// the base directory.
			name:    "absolute path within base is still rejected",
			path:    filepath.Join(baseDir, "infra"),
			wantErr: fmt.Sprintf(`project path %q must be relative, not an absolute directory`, filepath.Join(baseDir, "infra")),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := fmt.Sprintf("version: 0.3\nprojects:\n  - path: %s", tt.path)
			_, err := parseConfigFile([]byte(content), nil, baseDir)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_ErrorSimplification(t *testing.T) {
	content := `
version: 0.2
projects:
  - unknown_field: foo
  - unknown_field: bar
  - unknown_field: baz
`

	_, err := parseConfigFile([]byte(content), nil, "")
	require.Error(t, err)
	assert.ErrorContains(t, err, "invalid config YAML: invalid config YAML: line 4: field unknown_field not found")
}

func TestLoad(t *testing.T) {
	tmp := t.TempDir()
	tests := []struct {
		error             error
		name              string
		contents          []byte
		expected          []*Project
		expectedSourceMap []TerraformRegexSource
	}{
		{
			name: "should parse valid projects (legacy version)",
			contents: []byte(`version: 0.2

projects:
  - path: path/to/my_terraform
  - path: path/to/my_terraform_two
    terraform_workspace: "development"
    terraform_cloud_host: "cloud_host"
    terraform_cloud_token: "cloud_token"
    usage_file: "usage/file"
`),
			expected: []*Project{
				{
					Name: "path-to-my_terraform",
					Path: "path/to/my_terraform",
				},
				{
					Name: "path-to-my_terraform_two",
					Path: "path/to/my_terraform_two",
					Terraform: ProjectTerraform{
						Workspace: "development",
						Cloud: TerraformCloud{
							Host:  "cloud_host",
							Token: "cloud_token",
						},
					},
					UsageFile: "usage/file",
				},
			},
		},
		{
			name: "should parse valid projects (current version)",
			contents: []byte(`version: 0.2

projects:
  - path: path/to/my_terraform
  - path: path/to/my_terraform_two
    terraform:
      workspace: "development"
      cloud:
        host: "cloud_host"
        token: "cloud_token"
    usage_file: "usage/file"
`),
			expected: []*Project{
				{
					Name: "path-to-my_terraform",
					Path: "path/to/my_terraform",
				},
				{
					Name: "path-to-my_terraform_two",
					Path: "path/to/my_terraform_two",
					Terraform: ProjectTerraform{
						Workspace: "development",
						Cloud: TerraformCloud{
							Host:  "cloud_host",
							Token: "cloud_token",
						},
					},
					UsageFile: "usage/file",
				},
			},
		},
		{
			name: "should not return error if no projects given",
			contents: []byte(`version: 0.1

projects:
`),
			expected: nil,
		},
		{
			name: "should report invalid indentation",
			contents: []byte(`version: 0.1

projects:
  - afdas: safasfddas
		`),
			error: fmt.Errorf("%w: yaml: line 4: found a tab character that violates indentation", ErrInvalidConfigYAML),
		},
		{
			name: "should error invalid project key given",
			contents: []byte(`version: 0.1

projects:
  - path: path/to/my_terraform
    invalid_key: "test"
`),
			error: fmt.Errorf("parsing config file failed, check file syntax: yaml: unmarshal errors:\n  line 5: field invalid_key not found in type config.Project"),
		},
		{
			name: "should error invalid version given",
			contents: []byte(`version: 81923.1

projects:
  - path: path/to/my_terraform
`),
			error: fmt.Errorf("config file version v81923.1 is not supported, must be between 0.1 and 0.1"),
		},
		{
			name: "should parse valid terraform_source_map",
			contents: []byte(`version: 0.1

terraform_source_map:
  - match: "^ANOTHER_MODULE$"
    replace: "github.com/CentricaDevOps/networks-aws-modules//modules/another?ref=another_v1.0.0"

projects:
  - path: path/to/my_terraform
`),
			expectedSourceMap: []TerraformRegexSource{
				{
					Match:   "^ANOTHER_MODULE$",
					Replace: "github.com/CentricaDevOps/networks-aws-modules//modules/another?ref=another_v1.0.0",
				},
			},
			expected: []*Project{
				{
					Name: "main",
					Path: "path/to/my_terraform",
					// the repo-level terraform source map is folded into the project's plugin blob as
					// regex_source_map (for older parsers) and regex_source_rules (in order).
					Plugins: map[string]map[string]any{
						"terraform": {
							"regex_source_map": map[string]any{
								"^ANOTHER_MODULE$": "github.com/CentricaDevOps/networks-aws-modules//modules/another?ref=another_v1.0.0",
							},
							"regex_source_rules": []any{
								map[string]any{
									"match":   "^ANOTHER_MODULE$",
									"replace": "github.com/CentricaDevOps/networks-aws-modules//modules/another?ref=another_v1.0.0",
								},
							},
						},
					},
				},
			},
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(tmp, fmt.Sprintf("conf-%d.yaml", i))
			err := os.WriteFile(path, tt.contents, os.ModePerm) // nolint: gosec
			require.NoError(t, err)

			// we need to remove INFRACOST_TERRAFORM_CLOUD_TOKEN value for these tests.
			// as CI uses INFRACOST_TERRAFORM_CLOUD_TOKEN for private registry tests. This means the expected value
			// will be inconsistent and show "***".
			key := "INFRACOST_TERRAFORM_CLOUD_TOKEN"
			v := os.Getenv(key)
			_ = os.Unsetenv(key)

			if v != "" {
				defer func() {
					_ = os.Setenv(key, v)
				}()
			}

			c, err := LoadConfigFile(t.Context(), path, tmp, WithLoadPluginDir(TestPluginDir))
			if tt.error != nil {
				require.Error(t, tt.error, err)
			} else {
				require.NoError(t, err)
				require.EqualValues(t, tt.expected, c.Projects)
				require.EqualValues(t, tt.expectedSourceMap, c.Terraform.SourceMap)
			}
		})
	}
}

func loadTestConfig(t *testing.T, contents string) (*Config, error) {
	t.Helper()
	tmp := t.TempDir()
	path := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return LoadConfigFile(t.Context(), path, tmp, WithLoadPluginDir(TestPluginDir))
}

func TestLoad_RegexSourceMapKeepsFileOrder(t *testing.T) {
	c, err := loadTestConfig(t, `version: 0.3
projects:
  - path: app
    terraform:
      regex_source_map:
        z: "1"
        a: "2"
        m: "3"
`)
	require.NoError(t, err)
	require.Len(t, c.Projects, 1)
	blob := c.Projects[0].Plugins["terraform"]
	assert.Equal(t, []any{
		map[string]any{"match": "z", "replace": "1"},
		map[string]any{"match": "a", "replace": "2"},
		map[string]any{"match": "m", "replace": "3"},
	}, blob["regex_source_rules"])
	assert.Equal(t, map[string]any{"z": "1", "a": "2", "m": "3"}, blob["regex_source_map"])

	out, err := yaml.Marshal(c)
	require.NoError(t, err)
	assert.Contains(t, string(out), "regex_source_map:\n            z: \"1\"\n            a: \"2\"\n            m: \"3\"\n")
	assert.NotContains(t, string(out), "regex_source_rules")
}

func TestLoad_RepoRegexSourceMapMergesWithProject(t *testing.T) {
	c, err := loadTestConfig(t, `version: 0.3
terraform:
  defaults:
    regex_source_map:
      z: "1"
      a: "2"
projects:
  - path: app
  - path: other
    terraform:
      regex_source_map:
        a: "project"
        b: "3"
`)
	require.NoError(t, err)
	require.Len(t, c.Projects, 2)
	assert.Equal(t, []any{
		map[string]any{"match": "z", "replace": "1"},
		map[string]any{"match": "a", "replace": "2"},
	}, c.Projects[0].Plugins["terraform"]["regex_source_rules"])
	assert.Equal(t, []any{
		map[string]any{"match": "a", "replace": "project"},
		map[string]any{"match": "b", "replace": "3"},
		map[string]any{"match": "z", "replace": "1"},
	}, c.Projects[1].Plugins["terraform"]["regex_source_rules"])
	assert.Equal(t, map[string]any{"z": "1", "a": "project", "b": "3"}, c.Projects[1].Plugins["terraform"]["regex_source_map"])
}

func TestLoad_TerraformSourceMapKeepsOrder(t *testing.T) {
	c, err := loadTestConfig(t, `version: 0.2
terraform_source_map:
  - match: z
    replace: "1"
  - match: a
    replace: "2"
  - match: z
    replace: "3"
projects:
  - path: app
`)
	require.NoError(t, err)
	blob := c.Projects[0].Plugins["terraform"]
	assert.Equal(t, []any{
		map[string]any{"match": "z", "replace": "3"},
		map[string]any{"match": "a", "replace": "2"},
	}, blob["regex_source_rules"])
	assert.Equal(t, map[string]any{"z": "3", "a": "2"}, blob["regex_source_map"])
}

func TestGenerateFillsCDKBlockWhenFeatureFlagEnabled(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "main.tf"), []byte(`variable "x" {}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))
	cfg, err := Generate(t.Context(), tmp, WithPluginDir(TestPluginDir), WithTemplate(`version: 0.3
cdk:
  defaults:
    context:
      foo: bar
`))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
	require.Equal(t, "foo/cdk.json", cfg.CDK.Projects[0].CdkConfigPath)
	require.True(t, cfg.CDK.Projects[0].Context.IsSet)
	require.Equal(t, map[string]string{"foo": "bar"}, cfg.CDK.Projects[0].Context.Value)
	require.Equal(t, []string{"package.json"}, cfg.CDK.Projects[0].PackageManifestPaths)
}

func TestGenerateDetectsCDK(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "main.tf"), []byte(`variable "x" {}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	cfg, err := Generate(t.Context(), tmp, WithPluginDir(TestPluginDir))
	require.NoError(t, err)
	require.NotEmpty(t, cfg.CDK.Projects)
}

func TestGenerateAutodetectsEmptyCDKBlock(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "main.tf"), []byte(`variable "x" {}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	cfg, err := Generate(t.Context(), tmp, WithPluginDir(TestPluginDir), WithTemplate(`version: 0.2
cdk:
`))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
	require.Equal(t, "foo/cdk.json", cfg.CDK.Projects[0].CdkConfigPath)
	require.Equal(t, []string{"package.json"}, cfg.CDK.Projects[0].PackageManifestPaths)
}

func TestMergeCDKEntriesWithAutodetect_ForgivingExamples(t *testing.T) {
	// Set up a temp dir with foo/cdk.json and foo/package.json so cdk.GenerateConfig detects them
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	testCases := []struct {
		name     string
		input    []*cdk.ConfigEntry
		expected []*cdk.ConfigEntry
	}{
		{
			name:  "missingEverything",
			input: []*cdk.ConfigEntry{{}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath:        "foo/cdk.json",
				PackageManifestPaths: []string{"package.json"},
			}},
		},
		{
			name: "contextOnly",
			input: []*cdk.ConfigEntry{{
				Context: cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath:        "foo/cdk.json",
				Context:              cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
				PackageManifestPaths: []string{"package.json"},
			}},
		},
		{
			name: "pathOnly",
			input: []*cdk.ConfigEntry{{
				CdkConfigPath: "cdk.json",
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath: "cdk.json",
			}},
		},
		{
			name: "package_manifest_pathsOnly",
			input: []*cdk.ConfigEntry{{
				PackageManifestPaths: []string{"package.json"},
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath:        "foo/cdk.json",
				PackageManifestPaths: []string{"package.json"},
			}},
		},
		{
			name: "pathAndPackageManifestPaths",
			input: []*cdk.ConfigEntry{{
				CdkConfigPath:        "cdk.json",
				PackageManifestPaths: []string{"package.json"},
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath:        "cdk.json",
				PackageManifestPaths: []string{"package.json"},
			}},
		},
		{
			name: "pathAndContext",
			input: []*cdk.ConfigEntry{{
				CdkConfigPath: "cdk.json",
				Context:       cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath: "cdk.json",
				Context:       cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
			}},
		},
		{
			name: "contextAndPackageManifestPaths",
			input: []*cdk.ConfigEntry{{
				Context:              cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
				PackageManifestPaths: []string{"package.json"},
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath:        "foo/cdk.json",
				Context:              cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
				PackageManifestPaths: []string{"package.json"},
			}},
		},
		{
			name: "fullyConfigured",
			input: []*cdk.ConfigEntry{{
				CdkConfigPath:        "cdk.json",
				Context:              cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
				PackageManifestPaths: []string{"package.json"},
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath:        "cdk.json",
				Context:              cdk.FromMapPtr(&map[string]string{"foo": "bar"}),
				PackageManifestPaths: []string{"package.json"},
			}},
		},
		{
			name: "pathMatchesDetected",
			input: []*cdk.ConfigEntry{{
				CdkConfigPath: "foo/cdk.json",
			}},
			expected: []*cdk.ConfigEntry{{
				CdkConfigPath:        "foo/cdk.json",
				PackageManifestPaths: []string{"package.json"},
			}},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := mergeCDKEntriesWithAutodetect(tmp, tc.input, cdk.Defaults{}, false, false)
			require.NoError(t, err)
			require.Equal(t, tc.expected, result)
		})
	}
}

func TestMergeCDKEntriesWithAutodetect_GlobalOverlaysApplyToDetectedEntries(t *testing.T) {
	// Set up a temp dir with foo/cdk.json, foo/package.json, bar/cdk.json, bar/package.json
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "bar"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "bar", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	ctxMap := map[string]string{"foo": "bar"}
	input := []*cdk.ConfigEntry{
		{Context: cdk.FromMapPtr(&ctxMap)},
		{PackageManifestPaths: []string{"package.json"}},
	}

	result, err := mergeCDKEntriesWithAutodetect(tmp, input, cdk.Defaults{}, false, false)
	require.NoError(t, err)
	require.Len(t, result, 2)

	require.Equal(t, "bar/cdk.json", result[0].CdkConfigPath)
	require.Equal(t, []string{"package.json"}, result[0].PackageManifestPaths)
	require.True(t, result[0].Context.IsSet)
	require.Equal(t, map[string]string{"foo": "bar"}, result[0].Context.Value)

	require.Equal(t, "foo/cdk.json", result[1].CdkConfigPath)
	require.Equal(t, []string{"package.json"}, result[1].PackageManifestPaths)
	require.True(t, result[1].Context.IsSet)
	require.Equal(t, map[string]string{"foo": "bar"}, result[1].Context.Value)
}

func TestMergeCDKEntriesWithAutodetect_GlobalOverlayDoesNotOverrideLocal(t *testing.T) {
	// Set up a temp dir with foo/cdk.json and foo/package.json
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	ctxMap1 := map[string]string{"foo": "bar"}
	ctxMap2 := map[string]string{"local": "value"}
	input := []*cdk.ConfigEntry{
		{Context: cdk.FromMapPtr(&ctxMap1)},
		{
			CdkConfigPath: "foo/cdk.json",
			Context:       cdk.FromMapPtr(&ctxMap2),
		},
	}

	result, err := mergeCDKEntriesWithAutodetect(tmp, input, cdk.Defaults{}, false, false)
	require.NoError(t, err)
	require.Len(t, result, 1)
	require.Equal(t, "foo/cdk.json", result[0].CdkConfigPath)
	require.Equal(t, []string{"package.json"}, result[0].PackageManifestPaths)
	require.True(t, result[0].Context.IsSet)
	require.Equal(t, map[string]string{"local": "value"}, result[0].Context.Value)
}

func TestLoadConfigFile_WithoutCDKBlocks(t *testing.T) {
	tmp := t.TempDir()
	configPath := filepath.Join(tmp, "infracost.yml")

	configContent := `version: 0.1

projects:
  - path: terraform/
    name: my-terraform
`

	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	cfg, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir))

	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Empty(t, cfg.CDK.Projects, "should have no CDK entries")
	require.Len(t, cfg.Projects, 1)
	require.Equal(t, "my-terraform", cfg.Projects[0].Name)
}

// TestLoadConfigFile_BackfillsMissingType checks that a hand-written config whose project omits
// `type:` gets its type filled in from the project's directory, rather than being left untyped
// (which defaults to terraform downstream and breaks non-terraform projects). See FIX-495.
func TestLoadConfigFile_BackfillsMissingType(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "tf"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "tf", "main.tf"), []byte(`variable "x" {}`), 0o600))

	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(`version: 0.1
projects:
  - path: tf
    name: my-project
`), 0o600))

	cfg, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir))
	require.NoError(t, err)
	require.Len(t, cfg.Projects, 1)
	assert.Equal(t, ProjectTypeTerraform, cfg.Projects[0].Type)
}

func TestLoadConfigFile_TypedProjectsNeedNoPlugins(t *testing.T) {
	tmp := t.TempDir()
	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(`version: 0.1
projects:
  - path: tf
    name: my-project
    type: terraform
`), 0o600))

	cfg, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(t.TempDir()))
	require.NoError(t, err)
	require.Len(t, cfg.Projects, 1)
	assert.Equal(t, ProjectTypeTerraform, cfg.Projects[0].Type)
}

func TestLoadConfigFile_TypelessProjectWithoutPluginsErrors(t *testing.T) {
	tmp := t.TempDir()
	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(`version: 0.1
projects:
  - path: tf
    name: my-project
`), 0o600))

	_, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(t.TempDir()))
	require.ErrorIs(t, err, ErrNoParserPlugins)
}

// TestLoadConfigFile_BackfillsMissingType_FilePath checks the backfill when a project path points at
// a single file rather than a directory - here a CloudFormation template referenced directly. Without
// file handling the directory sniff would fail and the project would wrongly default to terraform.
func TestLoadConfigFile_BackfillsMissingType_FilePath(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "cfn"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "cfn", "template.yml"), []byte(`Resources:
  MyResource:
    Type: AWS::EC2::Instance
    Properties:
      InstanceType: t2.micro
`), 0o600))

	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(`version: 0.1
projects:
  - path: cfn/template.yml
    name: my-cfn
`), 0o600))

	cfg, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir))
	require.NoError(t, err)
	require.Len(t, cfg.Projects, 1)
	assert.Equal(t, ProjectTypeCloudFormation, cfg.Projects[0].Type)
}

// TestLoadConfigFile_PreservesExplicitType checks that a user-provided type is never overwritten by
// the backfill, even when it disagrees with what the directory looks like.
func TestLoadConfigFile_PreservesExplicitType(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "tf"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "tf", "main.tf"), []byte(`variable "x" {}`), 0o600))

	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(`version: 0.1
projects:
  - path: tf
    name: my-project
    type: terragrunt
`), 0o600))

	cfg, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir))
	require.NoError(t, err)
	require.Len(t, cfg.Projects, 1)
	assert.Equal(t, ProjectTypeTerragrunt, cfg.Projects[0].Type)
}

// TestGenerate_CDKDefaults_WithTemplate_DefaultsOnly tests that cdk defaults in a template
// (without a cdk projects section) are applied to autodetected CDK entries
func TestGenerate_CDKDefaults_WithTemplate_DefaultsOnly(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "main.tf"), []byte(`variable "x" {}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	cfg, err := Generate(t.Context(), tmp, WithPluginDir(TestPluginDir), WithTemplate(`version: 0.3
cdk:
  defaults:
    context:
      org: acme
      env: prod
`))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
}

// TestGenerate_CDKDefaults_WithTemplate_PreservesLocalValues tests that cdk defaults
// don't override explicitly set context/env values in CDK entries
func TestGenerate_CDKDefaults_WithTemplate_PreservesLocalValues(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "main.tf"), []byte(`variable "x" {}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	cfg, err := Generate(t.Context(), tmp, WithPluginDir(TestPluginDir), WithTemplate(`version: 0.3
cdk:
  defaults:
    context:
      org: acme
      env: prod
  apps:
  - cdk_config_path: foo/cdk.json
    package_manifest_paths:
    - package.json
    context:
      org: local-org
      env: dev
`))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
}

// TestGenerate_CDKDefaults_WithTemplate_PartialOverride tests that cdk defaults
// are applied to missing fields while preserving explicitly set ones
func TestGenerate_CDKDefaults_WithTemplate_PartialOverride(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "main.tf"), []byte(`variable "x" {}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	cfg, err := Generate(t.Context(), tmp, WithPluginDir(TestPluginDir), WithTemplate(`version: 0.2
cdk_defaults:
  context:
    org: acme
    env: prod
cdk:
  - cdk_config_path: foo/cdk.json
    package_manifest_paths:
    - package.json
    context:
      org: local-org
`))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
}

// TestGenerate_CDKDefaults_WithTemplate_RepoConfigNoCDKBlock tests the scenario where:
// - Org template (dashboard) has cdk defaults but NO cdk projects block
// - Autodetect finds CDK entries
// - Defaults should be applied to autodetected CDK entries
func TestGenerate_CDKDefaults_WithTemplate_RepoConfigNoCDKBlock(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "main.tf"), []byte(`variable "x" {}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "foo"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "foo", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))

	cfg, err := Generate(t.Context(), tmp, WithPluginDir(TestPluginDir), WithTemplate(`version: 0.3
cdk:
  defaults:
    context:
      deployStack: cftp
      deployEnvironment: dev
`))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
}

func TestLoadConfigFile_DoesNotCallSynth(t *testing.T) {
	tmp := t.TempDir()
	configPath := filepath.Join(tmp, "infracost.yml")

	configContent := `version: 0.3

cdk:
  apps:
    - cdk_config_path: "cdk-app/cdk.json"

projects:
  - path: terraform/
    name: existing-terraform
`

	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	cfg, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir))

	require.NoError(t, err)
	require.NotNil(t, cfg)

	// Verify CDK block was parsed and finalized, but no CDK projects were added
	require.Len(t, cfg.CDK.Projects, 1)
	require.Len(t, cfg.Projects, 1)
	require.Equal(t, "existing-terraform", cfg.Projects[0].Name)
}

// TestLoadConfigFile_SkipCDK checks that WithLoadSkipCDK leaves the cdk section as written: a cdk
// entry without a cdk_config_path would otherwise walk the repo for CDK apps and merge them in.
func TestLoadConfigFile_SkipCDK(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "cdk-app"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "cdk-app", "cdk.json"), []byte(`{"app":"ts-node"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "package.json"), []byte("{}"), 0o600))
	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(skipCDKConfig), 0o600))

	cfg, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
	require.Equal(t, "cdk-app/cdk.json", cfg.CDK.Projects[0].CdkConfigPath, "without the option, the app is detected")

	cfg, err = LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir), WithLoadSkipCDK(true))
	require.NoError(t, err)
	require.Len(t, cfg.CDK.Projects, 1)
	require.Empty(t, cfg.CDK.Projects[0].CdkConfigPath, "the entry is left as written")
	require.Len(t, cfg.Projects, 1)
	require.Equal(t, "existing-terraform", cfg.Projects[0].Name)
}

// TestLoadConfigFile_SkipCDKUnreadableDir checks that with WithLoadSkipCDK, a directory the CDK
// walk can't read doesn't fail the load.
func TestLoadConfigFile_SkipCDKUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read any directory")
	}
	tmp := t.TempDir()
	locked := filepath.Join(tmp, "locked")
	require.NoError(t, os.MkdirAll(locked, 0o700))
	require.NoError(t, os.Chmod(locked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(skipCDKConfig), 0o600))

	_, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir))
	require.ErrorIs(t, err, ErrInvalidConfigYAML, "without the option, the walk fails the load")

	_, err = LoadConfigFile(t.Context(), configPath, tmp, WithLoadPluginDir(TestPluginDir), WithLoadSkipCDK(true))
	require.NoError(t, err)
}

const skipCDKConfig = `version: 0.3

cdk:
  apps:
    - context:
        env: prod

projects:
  - path: terraform/
    name: existing-terraform
    type: terraform
`

func TestLoadConfigFile_TypelessProjectWithEmptySuppliedIdentifierErrors(t *testing.T) {
	tmp := t.TempDir()
	configPath := filepath.Join(tmp, "infracost.yml")
	require.NoError(t, os.WriteFile(configPath, []byte(`version: 0.1
projects:
  - path: tf
    name: my-project
`), 0o600))

	_, err := LoadConfigFile(t.Context(), configPath, tmp, WithLoadIdentifier(&plugin.Identifier{}))
	require.ErrorIs(t, err, ErrNoParserPlugins)
}
