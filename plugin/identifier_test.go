package plugin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	projecttype "github.com/infracost/go-proto/pkg/project"
	pb "github.com/infracost/proto/gen/go/infracost/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// recordingParser is a ParserServiceClient that records the IdentifyProjects
// requests it receives and claims every directory.
type recordingParser struct {
	pb.ParserServiceClient
	requests []*pb.IdentifyProjectsRequest
}

func (r *recordingParser) IdentifyProjects(_ context.Context, in *pb.IdentifyProjectsRequest, _ ...grpc.CallOption) (*pb.IdentifyProjectsResponse, error) {
	r.requests = append(r.requests, in)
	return &pb.IdentifyProjectsResponse{Directory: true}, nil
}

func TestIdentifyDirectory_PassesRepoRoot(t *testing.T) {
	tests := []struct {
		name     string
		repoRoot string
	}{
		{"repo root known", "/repo"},
		{"repo root unknown", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parser := &recordingParser{}
			identifier := &Identifier{plugins: []*Plugin{{
				info:   &pb.GetPluginInfoResponse{Name: "fake"},
				parser: parser,
			}}}

			result := identifier.IdentifyDirectory(context.Background(), "/repo/app", tt.repoRoot, false, []string{"prod"})
			require.NotNil(t, result)

			require.Len(t, parser.requests, 1)
			assert.Equal(t, "/repo/app", parser.requests[0].Directory)
			assert.Equal(t, tt.repoRoot, parser.requests[0].RepoDirectory)
			assert.Equal(t, []string{"prod"}, parser.requests[0].EnvironmentNames)
		})
	}
}

// seedingParser claims every directory with a seed blob, and records the
// IdentifyEnvironments requests it receives.
type seedingParser struct {
	pb.ParserServiceClient
	seed                []byte
	environmentRequests []*pb.IdentifyEnvironmentsRequest
}

func (s *seedingParser) IdentifyProjects(context.Context, *pb.IdentifyProjectsRequest, ...grpc.CallOption) (*pb.IdentifyProjectsResponse, error) {
	return &pb.IdentifyProjectsResponse{Directory: true, RawOptions: s.seed}, nil
}

func (s *seedingParser) IdentifyEnvironments(_ context.Context, in *pb.IdentifyEnvironmentsRequest, _ ...grpc.CallOption) (*pb.IdentifyEnvironmentsResponse, error) {
	s.environmentRequests = append(s.environmentRequests, in)
	return &pb.IdentifyEnvironmentsResponse{}, nil
}

// The seed blob a plugin's IdentifyProjects returns for a directory project
// comes back to its IdentifyEnvironments for that project, as the proto
// documents.
func TestIdentifier_ForwardsSeedRawOptions(t *testing.T) {
	parser := &seedingParser{seed: []byte(`{"seed":true}`)}
	identifier := &Identifier{plugins: []*Plugin{{
		info:   &pb.GetPluginInfoResponse{Name: "fake"},
		parser: parser,
	}}}

	result := identifier.IdentifyDirectory(context.Background(), "/repo/app", "/repo", false, nil)
	require.NotNil(t, result)
	assert.Equal(t, parser.seed, result.RawOptions)

	_, authoritative, err := identifier.IdentifyEnvironments(context.Background(), "/repo/app", "fake", nil, result.RawOptions, []string{"prod"})
	require.NoError(t, err)
	assert.True(t, authoritative)

	require.Len(t, parser.environmentRequests, 1)
	assert.Equal(t, parser.seed, parser.environmentRequests[0].RawOptions)
	assert.Equal(t, []string{"prod"}, parser.environmentRequests[0].EnvironmentNames)
}

func TestCanonicalPaths(t *testing.T) {
	// A symlink to the repo stands in for e.g. macOS /tmp -> /private/tmp: the tree walk resolves
	// dir, but the repo root it was given is still the symlinked path.
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "app"), 0o755))
	require.NoError(t, os.Mkdir(repo+"-other", 0o755))
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.Mkdir(outside, 0o755))
	link := filepath.Join(base, "link")
	require.NoError(t, os.Symlink(repo, link))
	require.NoError(t, os.Symlink(outside, filepath.Join(repo, "escape")))

	resolvedRepo, err := filepath.EvalSymlinks(repo)
	require.NoError(t, err)
	resolvedApp := filepath.Join(resolvedRepo, "app")

	tests := []struct {
		name         string
		dir          string
		repoRoot     string
		wantDir      string
		wantRepoRoot string
		wantOK       bool
	}{
		{"same form", filepath.Join(repo, "app"), repo, resolvedApp, resolvedRepo, true},
		{"dir is the root", repo, repo, resolvedRepo, resolvedRepo, true},
		{"resolved dir, symlinked root", resolvedApp, link, resolvedApp, resolvedRepo, true},
		{"symlinked dir, resolved root", filepath.Join(link, "app"), resolvedRepo, resolvedApp, resolvedRepo, true},
		{"uncleaned paths", repo + "/./app/", repo + "/", resolvedApp, resolvedRepo, true},
		{"symlink out of the repo", filepath.Join(repo, "escape"), repo, filepath.Join(filepath.Dir(resolvedRepo), "outside"), resolvedRepo, false},
		{"sibling sharing a prefix", repo + "-other", repo, resolvedRepo + "-other", resolvedRepo, false},
		{"root unknown", filepath.Join(repo, "app"), "", resolvedApp, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, repoRoot, ok := canonicalPaths(tt.dir, tt.repoRoot)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantDir, dir)
			assert.Equal(t, tt.wantRepoRoot, repoRoot)
		})
	}
}

// A directory that resolves outside the repository is skipped: no plugin is asked about it.
func TestIdentifyDirectory_SkipsDirOutsideRepo(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.Mkdir(repo, 0o755))
	require.NoError(t, os.Mkdir(outside, 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(repo, "escape")))

	parser := &recordingParser{}
	identifier := &Identifier{plugins: []*Plugin{{
		info:   &pb.GetPluginInfoResponse{Name: "fake"},
		parser: parser,
	}}}

	assert.Nil(t, identifier.IdentifyDirectory(context.Background(), filepath.Join(repo, "escape"), repo, false, nil))
	assert.Empty(t, parser.requests)
}

// fixedParser answers IdentifyProjects with a fixed response.
type fixedParser struct {
	pb.ParserServiceClient
	resp *pb.IdentifyProjectsResponse
}

func (f *fixedParser) IdentifyProjects(context.Context, *pb.IdentifyProjectsRequest, ...grpc.CallOption) (*pb.IdentifyProjectsResponse, error) {
	return f.resp, nil
}

func fakePlugin(name string, priority uint32, resp *pb.IdentifyProjectsResponse) *Plugin {
	return &Plugin{
		info:         &pb.GetPluginInfoResponse{Name: name},
		parserConfig: &pb.GetParserConfigResponse{IdentificationPriority: priority},
		parser:       &fixedParser{resp: resp},
	}
}

func identify(plugins ...*Plugin) *IdentificationResult {
	sortByPriority(plugins)
	identifier := &Identifier{plugins: plugins}
	return identifier.IdentifyDirectory(context.Background(), "/repo/infra", "/repo", false, nil)
}

func TestIdentifyDirectory_MergesFileLevelPlugins(t *testing.T) {
	tests := []struct {
		name      string
		plugins   []*Plugin
		wantFiles map[string]projecttype.Type
		wantDeps  []string
	}{
		{
			name: "compiled output is a dependency of the higher priority",
			plugins: []*Plugin{
				fakePlugin("arm", 0, &pb.IdentifyProjectsResponse{Files: []string{"azuredeploy.json", "other.json"}}),
				fakePlugin("bicep", 1, &pb.IdentifyProjectsResponse{Files: []string{"main.bicep"}, DependencyPaths: []string{"azuredeploy.json"}}),
			},
			wantFiles: map[string]projecttype.Type{"main.bicep": "bicep", "other.json": "arm"},
			wantDeps:  []string{"azuredeploy.json"},
		},
		{
			name: "shared file goes to the higher priority",
			plugins: []*Plugin{
				fakePlugin("low", 0, &pb.IdentifyProjectsResponse{Files: []string{"a.json", "b.json"}}),
				fakePlugin("high", 5, &pb.IdentifyProjectsResponse{Files: []string{"a.json"}}),
			},
			wantFiles: map[string]projecttype.Type{"a.json": "high", "b.json": "low"},
		},
		{
			name: "absolute file and relative dependency compare equal",
			plugins: []*Plugin{
				fakePlugin("low", 0, &pb.IdentifyProjectsResponse{Files: []string{"/repo/infra/out.json", "/repo/infra/other.json"}}),
				fakePlugin("high", 1, &pb.IdentifyProjectsResponse{Files: []string{"main.src"}, DependencyPaths: []string{"./out.json"}}),
			},
			wantFiles: map[string]projecttype.Type{"main.src": "high", "other.json": "low"},
			wantDeps:  []string{"out.json"},
		},
		{
			name: "own dependency does not drop own file",
			plugins: []*Plugin{
				fakePlugin("only", 0, &pb.IdentifyProjectsResponse{Files: []string{"a.json"}, DependencyPaths: []string{"a.json"}}),
			},
			wantFiles: map[string]projecttype.Type{"a.json": "only"},
			wantDeps:  []string{"a.json"},
		},
		{
			name: "one plugin only",
			plugins: []*Plugin{
				fakePlugin("arm", 0, &pb.IdentifyProjectsResponse{Files: []string{"a.json", "/repo/infra/b.json"}}),
				fakePlugin("other", 1, &pb.IdentifyProjectsResponse{}),
			},
			wantFiles: map[string]projecttype.Type{"a.json": "arm", "b.json": "arm"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := identify(tt.plugins...)
			require.NotNil(t, result)
			assert.Equal(t, projecttype.Unknown, result.DirectoryType)
			assert.Equal(t, tt.wantFiles, result.FileTypes)
			assert.Equal(t, tt.wantDeps, result.DependencyPaths)
		})
	}
}

func TestIdentifyDirectory_NoFilesClaimed(t *testing.T) {
	result := identify(
		fakePlugin("high", 1, &pb.IdentifyProjectsResponse{DependencyPaths: []string{"a.json"}}),
		fakePlugin("low", 0, &pb.IdentifyProjectsResponse{Files: []string{"a.json"}}),
	)
	assert.Nil(t, result)
}

func TestIdentifyDirectory_DirectoryPluginWins(t *testing.T) {
	result := identify(
		fakePlugin("files", 1, &pb.IdentifyProjectsResponse{Files: []string{"main.bicep"}}),
		fakePlugin("terraform", 0, &pb.IdentifyProjectsResponse{Directory: true, DependencyPaths: []string{"../modules"}}),
	)
	require.NotNil(t, result)
	assert.Equal(t, projecttype.Type("terraform"), result.DirectoryType)
	assert.Nil(t, result.FileTypes)
	assert.Equal(t, []string{"../modules"}, result.DependencyPaths)
}

func TestIdentifyDirectory_SamePriorityIgnoresRegistrationOrder(t *testing.T) {
	a := func() *Plugin { return fakePlugin("a", 0, &pb.IdentifyProjectsResponse{Files: []string{"x.json"}}) }
	b := func() *Plugin {
		return fakePlugin("b", 0, &pb.IdentifyProjectsResponse{Files: []string{"x.json", "y.json"}})
	}

	first := identify(a(), b())
	second := identify(b(), a())
	require.NotNil(t, first)
	assert.Equal(t, first, second)
	assert.Equal(t, map[string]projecttype.Type{"x.json": "a", "y.json": "b"}, first.FileTypes)
}

func TestIdentifyDirectory_SingleFileModeIgnoresDirectoryDeps(t *testing.T) {
	plugins := []*Plugin{
		fakePlugin("terraform", 1, &pb.IdentifyProjectsResponse{Directory: true, DependencyPaths: []string{"azuredeploy.json"}}),
		fakePlugin("arm", 0, &pb.IdentifyProjectsResponse{Files: []string{"azuredeploy.json"}}),
	}
	sortByPriority(plugins)
	identifier := &Identifier{plugins: plugins}
	result := identifier.IdentifyDirectory(context.Background(), "/repo/infra", "/repo", true, nil)
	require.NotNil(t, result)
	assert.Equal(t, map[string]projecttype.Type{"azuredeploy.json": "arm"}, result.FileTypes)
	assert.Empty(t, result.DependencyPaths)
}

func TestIdentifyDirectory_PrimaryTypeIsHighestPriority(t *testing.T) {
	result := identify(
		fakePlugin("arm", 0, &pb.IdentifyProjectsResponse{Files: []string{"other.json"}}),
		fakePlugin("bicep", 1, &pb.IdentifyProjectsResponse{Files: []string{"main.bicep"}}),
	)
	require.NotNil(t, result)
	assert.Equal(t, projecttype.Type("bicep"), result.PrimaryType)
}
