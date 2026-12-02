package plugin

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	projecttype "github.com/infracost/go-proto/pkg/project"
	pb "github.com/infracost/proto/gen/go/infracost/plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Identifier struct {
	dir     string
	plugins []*Plugin
}

func CreateIdentifier(ctx context.Context, pluginDir string) (*Identifier, error) {
	manager, err := NewManager(pluginDir)
	if err != nil {
		return nil, err
	}
	plugins, err := manager.List(ctx)
	if err != nil {
		return nil, err
	}
	sortByPriority(plugins)
	return &Identifier{dir: manager.dir, plugins: plugins}, nil
}

// sortByPriority orders plugins by identification priority, highest first. Ties are broken by
// project type, so the order doesn't depend on the order the plugins were found in.
func sortByPriority(plugins []*Plugin) {
	slices.SortStableFunc(plugins, func(a, b *Plugin) int {
		if c := cmp.Compare(b.parserConfig.GetIdentificationPriority(), a.parserConfig.GetIdentificationPriority()); c != 0 {
			return c
		}
		return cmp.Compare(a.ProjectType(), b.ProjectType())
	})
}

type IdentificationResult struct {
	DirectoryType projecttype.Type
	FileTypes     map[string]projecttype.Type
	// PrimaryType is the type of the highest-priority plugin that claimed a file.
	PrimaryType     projecttype.Type
	DependencyPaths []string
	// RawOptions is the seed parse-options blob the plugin returned for a directory project
	// (always JSON, opaque here). It is handed back to the same plugin's IdentifyEnvironments
	// for that project, to refine into each environment's blob.
	RawOptions []byte
}

// Exclusions are the conditions under which a plugin's projects should be dropped, as declared
// by that plugin in GetParserConfig. A plugin that declares neither is never excluded.
type Exclusions struct {
	// IfRepoContains lists project types whose presence anywhere in the repo excludes this
	// plugin's projects - Terraform declares Terragrunt, because a Terragrunt repo drives its
	// Terraform directories through Terragrunt.
	IfRepoContains []projecttype.Type
	// IfInside lists project types that exclude this plugin's projects when one of them owns an
	// ancestor directory - CloudFormation declares Terraform and Terragrunt, because a template
	// nested inside one is usually an artifact of it.
	IfInside []projecttype.Type
}

// IsZero reports whether the plugin declared no exclusion conditions at all.
func (e Exclusions) IsZero() bool {
	return len(e.IfRepoContains) == 0 && len(e.IfInside) == 0
}

// ProjectExclusions returns the exclusion conditions declared by each plugin, keyed by the
// project type it owns. Types whose plugin declared nothing are absent from the map.
func (i *Identifier) ProjectExclusions() map[projecttype.Type]Exclusions {
	exclusions := make(map[projecttype.Type]Exclusions, len(i.plugins))

	for _, plugin := range i.plugins {
		if plugin.parserConfig == nil {
			continue
		}

		e := Exclusions{
			IfRepoContains: projectTypes(plugin.parserConfig.ExcludeIfRepoContains),
			IfInside:       projectTypes(plugin.parserConfig.ExcludeIfInside),
		}
		if e.IsZero() {
			continue
		}

		exclusions[plugin.ProjectType()] = e
	}

	return exclusions
}

func projectTypes(names []string) []projecttype.Type {
	if len(names) == 0 {
		return nil
	}
	out := make([]projecttype.Type, 0, len(names))
	for _, name := range names {
		out = append(out, projecttype.Type(name))
	}
	return out
}

// Environment is the plugin-agnostic view of a single environment (e.g. a dev/staging/prod
// variant of a project) returned by a plugin's IdentifyEnvironments RPC. It mirrors the proto
// Environment message but keeps the generated type out of the autodetect package, matching the
// boundary IdentificationResult already establishes.
type Environment struct {
	Name            string
	Path            string
	Files           []string
	DependencyPaths []string
	// RawOptions is the plugin-authored, opaque parse-options blob (always JSON) for this
	// environment. The caller persists it under plugins.<name> in the config file and forwards it
	// verbatim into Parse; it is never interpreted here.
	RawOptions []byte
}

// AttributedVarFile is the plugin-agnostic view of a var file the caller has already attributed
// to a project (including cross-directory sibling/pibling association) and passes into the
// IdentifyEnvironments RPC. It mirrors the proto AttributedVarFile message but keeps the generated
// type out of the autodetect package. Terraform/Terragrunt only - see the proto docs.
type AttributedVarFile struct {
	// Path to the file, relative to the project directory; may contain "..".
	Path string
	// Env is the resolved environment label; empty when the file applies to all environments.
	Env string
	// IsGlobal is true when the file is a global/shared input rather than environment-specific.
	IsGlobal bool
}

// Dir is the directory the plugins were loaded from.
func (i *Identifier) Dir() string {
	return i.dir
}

// Empty reports whether no parser plugins were found.
func (i *Identifier) Empty() bool {
	return len(i.plugins) == 0
}

// Close terminates every plugin subprocess held by the Identifier. Safe to
// call once; further use of the Identifier after Close is not supported.
func (i *Identifier) Close() {
	for _, p := range i.plugins {
		p.Close()
	}
	i.plugins = nil
}

// IdentifyDirectory asks each plugin, in priority order, whether dir is a project. repoRoot is the
// root of the repository being searched, passed to plugins so they can bound checks on dir's
// ancestors to the repository; it may be empty when the caller doesn't know it.
func (i *Identifier) IdentifyDirectory(ctx context.Context, dir, repoRoot string, singleFileMode bool, envNames []string) *IdentificationResult {
	dir, repoRoot, ok := canonicalPaths(dir, repoRoot)
	if !ok {
		// dir resolves outside the repository, e.g. through a symlink. Skip it, as the tree walk
		// skips symlinks that leave the repository: plugins aren't asked about it.
		return nil
	}
	// claimed holds the files a higher-priority plugin already took, as a project or a dependency.
	claimed := map[string]bool{}
	fileTypes := map[string]projecttype.Type{}
	var primary projecttype.Type
	var deps []string
	for _, plugin := range i.plugins {
		pluginType := plugin.ProjectType()
		result, err := plugin.IdentifyProjects(ctx, dir, repoRoot, envNames)
		if err != nil || result == nil {
			continue
		}
		if result.Directory && !singleFileMode {
			return &IdentificationResult{
				DirectoryType:   pluginType,
				FileTypes:       nil,
				DependencyPaths: result.DependencyPaths,
				RawOptions:      result.RawOptions,
			}
		}
		// Files first, so a plugin's own dependencies never take its own files.
		for _, file := range result.Files {
			file, ok := relativeTo(dir, file)
			if !ok || claimed[file] {
				continue
			}
			if primary == projecttype.Unknown {
				primary = pluginType
			}
			fileTypes[file] = pluginType
			claimed[file] = true
		}
		if result.Directory {
			continue
		}
		for _, dep := range result.DependencyPaths {
			dep, ok := relativeTo(dir, dep)
			if !ok || slices.Contains(deps, dep) {
				continue
			}
			claimed[dep] = true
			deps = append(deps, dep)
		}
	}
	if len(fileTypes) == 0 {
		return nil
	}
	return &IdentificationResult{
		FileTypes:       fileTypes,
		PrimaryType:     primary,
		DependencyPaths: deps,
	}
}

// relativeTo returns path relative to dir and cleaned, so paths from different plugins compare equal.
func relativeTo(dir, path string) (string, bool) {
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return "", false
		}
		path = rel
	}
	return filepath.Clean(path), true
}

// IdentifyEnvironments asks the plugin that owns projectType for the environments of the given
// project root (a directory previously returned by IdentifyProjects).
//
// The bool return distinguishes two cases the caller must treat differently:
//   - false: no plugin owns this type, or the owning plugin returned codes.Unimplemented (the
//     gRPC forward-compat signal that it doesn't implement this optional RPC). The caller should
//     route to its own format-specific fallback.
//   - true: a plugin answered authoritatively. The returned slice may be empty, which means "this
//     project genuinely has no variants" (yielding a single project) and must NOT trigger the
//     fallback.
//
// A non-nil error means the owning plugin implements the RPC but failed to answer (transport
// error, timeout, panic, malformed response). This is deliberately distinct from codes.Unimplemented:
// an unimplemented RPC is the expected forward-compat signal and yields (nil, false, nil) so the
// caller falls back, whereas a genuine failure is returned so the caller can abort rather than
// silently degrading to fallback behaviour that produces different results.
//
// attributedFiles carries the var files the caller has already attributed to this project so the
// owning plugin can reproduce that attribution rather than re-derive it. It is a Terraform/Terragrunt
// migration aid; other plugins ignore it.
//
// rawOptions is the seed blob the plugin's IdentifyProjects returned for this project root
// (IdentificationResult.RawOptions), handed back for the plugin to refine.
func (i *Identifier) IdentifyEnvironments(ctx context.Context, dir string, projectType projecttype.Type, attributedFiles []AttributedVarFile, rawOptions []byte, envNames []string) ([]Environment, bool, error) {
	for _, plugin := range i.plugins {
		pluginType := plugin.ProjectType()
		if pluginType != projectType {
			continue
		}

		pbAttributedFiles := make([]*pb.AttributedVarFile, 0, len(attributedFiles))
		for _, f := range attributedFiles {
			pbAttributedFiles = append(pbAttributedFiles, &pb.AttributedVarFile{
				Path:     f.Path,
				Env:      f.Env,
				IsGlobal: f.IsGlobal,
			})
		}

		result, err := plugin.parser.IdentifyEnvironments(ctx, &pb.IdentifyEnvironmentsRequest{
			Directory:        dir,
			AttributedFiles:  pbAttributedFiles,
			RawOptions:       rawOptions,
			EnvironmentNames: envNames,
		})
		if err != nil {
			// The RPC is optional: a plugin that doesn't implement it returns codes.Unimplemented.
			// That is the expected forward-compat signal, so we treat it as "no authoritative answer"
			// and let the caller fall back. Any other error means a plugin that DOES implement the RPC
			// failed to answer - we surface it so the caller can abort rather than silently degrade to
			// fallback behaviour that would produce a different result.
			if status.Code(err) == codes.Unimplemented {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("plugin %q failed to identify environments for %q: %w", pluginType, dir, err)
		}
		if result == nil {
			return nil, false, nil
		}

		environments := make([]Environment, 0, len(result.Environments))
		for _, e := range result.Environments {
			environments = append(environments, Environment{
				Name:            e.Name,
				Path:            e.Path,
				Files:           e.Files,
				DependencyPaths: e.DependencyPaths,
				RawOptions:      e.RawOptions,
			})
		}
		return environments, true, nil
	}

	return nil, false, nil
}

// canonicalPaths returns dir and repoRoot absolute, cleaned and with symlinks resolved, so they are
// in the same form as IdentifyProjectsRequest requires: callers may resolve one and not the other
// (the tree walk resolves dir but not the root). ok is false if dir is not inside repoRoot, e.g. a
// symlink pointing out of the repository. An empty repoRoot (unknown) stays empty and is always ok.
func canonicalPaths(dir, repoRoot string) (string, string, bool) {
	dir = canonicalPath(dir)
	if repoRoot == "" {
		return dir, "", true
	}
	repoRoot = canonicalPath(repoRoot)
	rel, err := filepath.Rel(repoRoot, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return dir, repoRoot, false
	}
	return dir, repoRoot, true
}

// canonicalPath makes path absolute and resolves its symlinks, falling back to the cleaned
// absolute path if it can't be resolved.
func canonicalPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
