package agy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
)

const outsideOfProjectID = "outside-of-project"

type desktopProjectFile struct {
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	ProjectResources projectResources `json:"projectResources"`
	PermissionGrants *permGrants      `json:"permissionGrants,omitempty"`
	Settings         map[string]any   `json:"settings"`
	IsWorkspaceOnly  bool             `json:"isWorkspaceOnly"`
	Sidecar          *sidecarRef      `json:"sidecar,omitempty"`
}

type projectResources struct {
	Resources []projectResource `json:"resources,omitempty"`
}

type projectResource struct {
	FolderURI string             `json:"folderUri,omitempty"`
	GitFolder *gitFolderResource `json:"gitFolder,omitempty"`
}

type gitFolderResource struct {
	FolderURI     string `json:"folderUri,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
}

type permGrants struct {
	V2Migrated bool `json:"v2Migrated"`
}

type sidecarRef struct {
	SidecarID string `json:"sidecarId,omitempty"`
}

type projectCatalog struct {
	dir          string
	dirExists    bool
	matchedID    string
	knownIDs     map[string]bool
	ownedByOther map[string]bool
}

func (a *Adapter) projectsDir() string {
	home := filepath.Clean(a.home)
	if abs, err := filepath.Abs(home); err == nil {
		home = abs
	}
	return filepath.Join(filepath.Dir(home), "config", "projects")
}

// scanDesktopProjects reads Antigravity Desktop's <gemini>/config/projects/*.json
// registry and identifies either an existing project matching targetCwd or
// project IDs that already belong to other folders or remote workspaces (so
// they are never reused cross-project).
func (a *Adapter) scanDesktopProjects(targetCwd string) (projectCatalog, error) {
	cat := projectCatalog{
		dir:          a.projectsDir(),
		knownIDs:     map[string]bool{},
		ownedByOther: map[string]bool{},
	}
	ents, err := os.ReadDir(cat.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cat, nil
		}
		return cat, fmt.Errorf("read projects dir %s: %w", cat.dir, err)
	}
	cat.dirExists = true

	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(cat.dir, name))
		if err != nil {
			continue
		}
		var proj desktopProjectFile
		if json.Unmarshal(raw, &proj) != nil {
			continue
		}
		id := strings.TrimSpace(proj.ID)
		if id == "" || id == defaultCLIProjectID || id == outsideOfProjectID {
			continue
		}
		if proj.Sidecar != nil && strings.TrimSpace(proj.Sidecar.SidecarID) != "" {
			cat.ownedByOther[id] = true
			continue
		}
		cat.knownIDs[id] = true

		hasResource := false
		matched := false
		for _, res := range proj.ProjectResources.Resources {
			for _, u := range []string{res.FolderURI, gitFolderURI(res.GitFolder)} {
				if strings.TrimSpace(u) == "" {
					continue
				}
				hasResource = true
				if p := FileURIToPath(u); p != "" && adapter.SameDir(p, targetCwd) {
					matched = true
				}
			}
		}
		if matched {
			if cat.matchedID == "" {
				cat.matchedID = id
			}
		} else if hasResource {
			cat.ownedByOther[id] = true
		}
	}
	return cat, nil
}

func gitFolderURI(g *gitFolderResource) string {
	if g == nil {
		return ""
	}
	return g.FolderURI
}

func projectDisplayName(cwd string) string {
	p := strings.TrimSpace(cwd)
	if len(p) >= 8 && strings.EqualFold(p[:8], `\\?\UNC\`) {
		p = `\\` + p[8:]
	} else if strings.HasPrefix(p, `\\?\`) {
		p = p[4:]
	}
	slash := strings.ReplaceAll(p, `\`, "/")
	trimmed := strings.TrimRight(slash, "/")
	if trimmed == "" {
		if strings.HasPrefix(slash, "/") {
			return "/"
		}
		return "Workspace"
	}
	base := path.Base(trimmed)
	if base != "" && base != "." && base != "/" {
		return base
	}
	return trimmed
}

func buildDesktopProjectJSON(projectID, cwd string) ([]byte, error) {
	uri := DesktopFileURI(cwd)
	if uri == "" {
		return nil, fmt.Errorf("cannot build project URI for %q", cwd)
	}
	doc := desktopProjectFile{
		ID:   projectID,
		Name: projectDisplayName(cwd),
		ProjectResources: projectResources{
			Resources: []projectResource{{FolderURI: uri}},
		},
		PermissionGrants: &permGrants{V2Migrated: true},
		Settings:         map[string]any{},
		IsWorkspaceOnly:  false,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// resolveDesktopProject determines the Desktop project_id for targetCwd and,
// when no existing project matches, prepares a new project definition file to
// be published in <gemini>/config/projects/<id>.json. It never steals a
// project_id belonging to a different folder.
func (a *Adapter) resolveDesktopProject(targetCwd, summaryMatchID string) (projectID, projectPath string, projectBytes []byte, err error) {
	cat, err := a.scanDesktopProjects(targetCwd)
	if err != nil {
		return "", "", nil, err
	}
	if cat.matchedID != "" {
		return cat.matchedID, "", nil, nil
	}
	if summaryMatchID != "" &&
		summaryMatchID != defaultCLIProjectID &&
		summaryMatchID != outsideOfProjectID &&
		!cat.ownedByOther[summaryMatchID] {
		// If the desktop projects directory doesn't exist (e.g. standalone
		// test home), reuse the matching workspace project_id without creating
		// a stray projects file; if it does exist and already knows this ID,
		// reuse it too.
		if !cat.dirExists || cat.knownIDs[summaryMatchID] {
			return summaryMatchID, "", nil, nil
		}
	}

	newID := ids.UUIDv4()
	raw, err := buildDesktopProjectJSON(newID, targetCwd)
	if err != nil {
		return "", "", nil, err
	}
	return newID, filepath.Join(cat.dir, newID+".json"), raw, nil
}
