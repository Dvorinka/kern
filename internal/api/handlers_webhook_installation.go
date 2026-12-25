package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

// installationRepo is the subset of a GitHub installation payload repository
// needed to auto-connect a project.
type installationRepo struct {
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

type installationPayload struct {
	Action       string `json:"action"`
	Installation struct {
		ID      int64 `json:"id"`
		AppID   int64 `json:"app_id"`
		Account struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"account"`
	} `json:"installation"`
	Repositories        []installationRepo `json:"repositories"`
	RepositoriesAdded   []installationRepo `json:"repositories_added"`
	RepositoriesRemoved []installationRepo `json:"repositories_removed"`
	RepositorySelection string             `json:"repository_selection"`
}

// resolveInstallationOrg maps an installation webhook to its owning org:
// registered app_id first, then the account login matching an org slug, then
// the single-org deployment fallback. Multiple orgs with no unique match are
// deliberately ambiguous and resolve to no org (never guess across tenants).
func (s *Server) resolveInstallationOrg(ctx context.Context, appID int64, accountLogin string) (uuid.UUID, bool) {
	if appID != 0 {
		if apps, err := s.Store.AllGitHubApps(ctx); err == nil {
			seen := map[uuid.UUID]struct{}{}
			for _, a := range apps {
				if a.AppID == appID {
					seen[a.OrgID] = struct{}{}
				}
			}
			if len(seen) == 1 {
				for id := range seen {
					return id, true
				}
			}
		}
	}
	if login := strings.TrimSpace(accountLogin); login != "" {
		if org, err := s.Store.OrgBySlug(ctx, login); err == nil {
			return org.ID, true
		}
	}
	if n, err := s.Store.CountOrgs(ctx); err == nil && n == 1 {
		if org, err := s.Store.FirstOrg(ctx); err == nil {
			return org.ID, true
		}
	}
	return uuid.Nil, false
}

// handleInstallationEvent implements R8.3: when the org opted into
// auto_connect_repos=on, GitHub App installation and installation_repositories
// webhooks idempotently create missing projects for the delivered repos and
// run initial workflow discovery. removed/deleted events are audited only;
// projects and historical runs are never deleted automatically.
func (s *Server) handleInstallationEvent(ctx context.Context, event string, body []byte) (status, detail string) {
	var p installationPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return "failed", "invalid installation webhook payload"
	}
	orgID, ok := s.resolveInstallationOrg(ctx, p.Installation.AppID, p.Installation.Account.Login)
	if !ok {
		return "ignored", "installation webhook does not uniquely map to an org"
	}
	action := strings.ToLower(strings.TrimSpace(p.Action))

	// Removal/deletion: audit only. Never delete projects or run history.
	if (event == "installation" && (action == "deleted" || action == "removed")) ||
		(event == "installation_repositories" && action == "removed") {
		removed := p.RepositoriesRemoved
		if event == "installation" {
			removed = p.Repositories
		}
		if len(removed) == 0 {
			s.Store.AuditMeta(ctx, orgID, nil, "github.installation_removed", p.Installation.Account.Login,
				map[string]any{"event": event, "action": action})
			return "processed", fmt.Sprintf("%s %s recorded; projects and run history preserved", event, action)
		}
		names := make([]string, 0, len(removed))
		for _, repo := range removed {
			full := strings.TrimSpace(repo.FullName)
			if full == "" {
				continue
			}
			names = append(names, full)
			s.Store.AuditMeta(ctx, orgID, nil, "github.installation_removed", full,
				map[string]any{"event": event, "action": action})
		}
		return "processed", fmt.Sprintf("%s %s recorded for %s; projects and run history preserved",
			event, action, strings.Join(names, ", "))
	}

	var repos []installationRepo
	switch {
	case event == "installation" && action == "created":
		repos = p.Repositories
	case event == "installation_repositories" && action == "added":
		repos = p.RepositoriesAdded
	default:
		return "ignored", fmt.Sprintf("%s %s is recorded but not acted on", event, action)
	}
	if len(repos) == 0 {
		return "ignored", "no repositories delivered to connect"
	}

	raw, err := s.Store.OrgSettings(ctx, orgID)
	if err != nil {
		return "failed", "could not read org settings"
	}
	if settingsValue(raw, "auto_connect_repos", "off") != "on" {
		return "ignored", "auto_connect_repos is off for this org"
	}

	ownerID, _ := s.Store.OrgOwnerUserID(ctx, orgID)
	var ownerPtr *uuid.UUID
	if ownerID != uuid.Nil {
		ownerPtr = &ownerID
	}
	user := store.User{OrgID: orgID, ID: ownerID}
	var created, already, syncNotes []string
	for _, repo := range repos {
		proj, isNew, cerr := s.connectInstallationRepo(ctx, orgID, repo)
		if cerr != nil {
			syncNotes = append(syncNotes, fmt.Sprintf("%s: %v", repo.FullName, cerr))
			continue
		}
		if isNew {
			created = append(created, proj.Slug)
			s.Store.AuditMeta(ctx, orgID, ownerPtr, "project.auto_connect", proj.Slug,
				map[string]any{"repo": proj.RepoFullName, "event": event, "action": action})
		} else {
			already = append(already, proj.Slug)
		}
		// Queue initial workflow discovery. Projects already exist even when
		// the GitHub fetch is unavailable; the error is reported in detail.
		if s.Orch != nil {
			if _, serr := s.syncProjectData(ctx, user, proj); serr != nil {
				syncNotes = append(syncNotes, proj.Slug+": sync failed: "+serr.Error())
			}
		}
	}
	if len(created) == 0 && len(already) == 0 {
		return "failed", strings.Join(syncNotes, "; ")
	}
	parts := []string{}
	if len(created) > 0 {
		parts = append(parts, "created: "+strings.Join(created, ", "))
	}
	if len(already) > 0 {
		parts = append(parts, "existing: "+strings.Join(already, ", "))
	}
	if len(syncNotes) > 0 {
		parts = append(parts, "notes: "+strings.Join(syncNotes, "; "))
	}
	return "processed", strings.Join(parts, "; ")
}

// connectInstallationRepo returns the existing project bound to repo in org
// (idempotent) or creates one with a slug derived safely from the repository
// name and a collision-safe numeric suffix.
func (s *Server) connectInstallationRepo(ctx context.Context, orgID uuid.UUID, repo installationRepo) (store.Project, bool, error) {
	full := strings.TrimSpace(repo.FullName)
	if full == "" {
		return store.Project{}, false, fmt.Errorf("repository full_name is empty")
	}
	if existing, err := s.Store.ProjectsByRepoFullName(ctx, full); err == nil {
		for _, p := range existing {
			if p.OrgID == orgID {
				return p, false, nil
			}
		}
	} else {
		return store.Project{}, false, err
	}
	name := strings.TrimSpace(repo.Name)
	if name == "" {
		name = path.Base(full)
	}
	baseSlug := autoConnectSlug(name)
	slug := baseSlug
	for i := 2; i < 1000; i++ {
		p, err := s.Store.Project(ctx, orgID, slug)
		if err == nil {
			if p.RepoFullName == full {
				return p, false, nil
			}
			slug = fmt.Sprintf("%s-%d", baseSlug, i)
			continue
		}
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		return store.Project{}, false, err
	}
	branch := strings.TrimSpace(repo.DefaultBranch)
	if branch == "" {
		branch = "main"
	}
	p, err := s.Store.CreateProject(ctx, orgID, slug, name,
		"https://github.com/"+full, full, "", branch)
	if err != nil {
		return store.Project{}, false, err
	}
	return p, true, nil
}

// autoConnectSlug converts a repository name into a URL-safe project slug:
// lowercase ASCII alphanumeric runs joined by single hyphens, bounded length.
func autoConnectSlug(name string) string {
	var b strings.Builder
	lastHyphen := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastHyphen = false
		case unicode.IsSpace(r) || r == '-' || r == '_' || r == '.' || r == '/':
			if b.Len() > 0 && !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		default:
			if b.Len() > 0 && !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "repo"
	}
	if len(slug) > 48 {
		slug = strings.Trim(slug[:48], "-")
		if slug == "" {
			slug = "repo"
		}
	}
	return slug
}
