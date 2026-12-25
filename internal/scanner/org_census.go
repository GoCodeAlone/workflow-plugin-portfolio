package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

// OrgRepo is GitHub's credential-visible repository inventory metadata only.
// No URL, token, raw response or source content is retained.
type OrgRepo struct {
	Name, Visibility, DefaultBranch, DefaultSHA string
	Archived, Fork, Empty                       bool
}

type OrgCensus struct {
	Organization string
	Expected     int
	Repos        []OrgRepo
}

const orgCensusQuery = `query($org:String!,$cursor:String) { organization(login:$org) { login repositories(first:100,after:$cursor,orderBy:{field:NAME,direction:ASC}) { totalCount pageInfo { hasNextPage endCursor } nodes { nameWithOwner visibility isArchived isFork isEmpty defaultBranchRef { name target { __typename ... on Commit { oid } } } } } } }`
const maxCensusPageBytes = 2 << 20
const maxCensusPages = 200

var censusName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
var censusSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ListOrgRepos enumerates every repository visible to the authenticated gh
// credential at github.com. The token's permissions limit what GitHub exposes;
// a complete census is not proof of access to every private organization repo.
// Partial pages are never returned as an authoritative inventory.
func ListOrgRepos(ctx context.Context, org string) (OrgCensus, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return listOrgRepos(ctx, org, ghCensusPage)
}

func ghCensusPage(ctx context.Context, org, cursor string) ([]byte, error) {
	args := []string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + orgCensusQuery, "-f", "org=" + org}
	if cursor != "" {
		args = append(args, "-f", "cursor="+cursor)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ErrGHUnavailable
	}
	if err = cmd.Start(); err != nil {
		return nil, ErrGHUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(stdout, maxCensusPageBytes+1))
	if err != nil || len(data) > maxCensusPageBytes {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, ErrGHUnavailable
	}
	if err = cmd.Wait(); err != nil {
		return nil, ErrGHUnavailable
	}
	return data, nil
}

type censusNodeWire struct {
	Name       string          `json:"nameWithOwner"`
	Visibility string          `json:"visibility"`
	Archived   *bool           `json:"isArchived"`
	Fork       *bool           `json:"isFork"`
	Empty      *bool           `json:"isEmpty"`
	Branch     json.RawMessage `json:"defaultBranchRef"`
}
type censusPageWire struct {
	Errors []json.RawMessage `json:"errors"`
	Data   struct {
		Organization *struct {
			Login        string `json:"login"`
			Repositories *struct {
				Total    *int              `json:"totalCount"`
				Nodes    []*censusNodeWire `json:"nodes"`
				PageInfo *struct {
					Next   *bool   `json:"hasNextPage"`
					Cursor *string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"repositories"`
		} `json:"organization"`
	} `json:"data"`
}

func listOrgRepos(ctx context.Context, org string, fetch func(context.Context, string, string) ([]byte, error)) (OrgCensus, error) {
	unavailable := func(reason string) (OrgCensus, error) {
		return OrgCensus{}, fmt.Errorf("%w: organization census %s", ErrGHUnavailable, reason)
	}
	if !censusName.MatchString(org) {
		return unavailable("invalid organization")
	}
	var result OrgCensus
	cursor := ""
	names, cursors := map[string]bool{}, map[string]bool{}
	for page := 0; page < maxCensusPages; page++ {
		if ctx.Err() != nil {
			return unavailable("canceled")
		}
		raw, err := fetch(ctx, org, cursor)
		if err != nil || len(raw) > maxCensusPageBytes {
			return unavailable("page unavailable")
		}
		var wire censusPageWire
		if json.Unmarshal(raw, &wire) != nil || len(wire.Errors) != 0 || wire.Data.Organization == nil {
			return unavailable("malformed or partial page")
		}
		o := wire.Data.Organization
		r := o.Repositories
		if !strings.EqualFold(o.Login, org) || r == nil || r.Total == nil || *r.Total < 0 || *r.Total > 100*maxCensusPages || r.Nodes == nil || len(r.Nodes) > 100 || r.PageInfo == nil || r.PageInfo.Next == nil {
			return unavailable("invalid page metadata")
		}
		if page == 0 {
			result.Organization = o.Login
			result.Expected = *r.Total
		} else if *r.Total != result.Expected || o.Login != result.Organization {
			return unavailable("inventory changed during pagination")
		}
		for _, n := range r.Nodes {
			if n == nil || n.Archived == nil || n.Fork == nil || n.Empty == nil || len(n.Branch) == 0 {
				return unavailable("missing repository metadata")
			}
			owner, name, ok := strings.Cut(n.Name, "/")
			if !ok || !strings.EqualFold(owner, org) || !censusName.MatchString(name) || name == "." || name == ".." || names[strings.ToLower(n.Name)] {
				return unavailable("duplicate or invalid repository identity")
			}
			switch n.Visibility {
			case "PUBLIC", "PRIVATE", "INTERNAL":
			default:
				return unavailable("invalid repository visibility")
			}
			entry := OrgRepo{Name: n.Name, Visibility: n.Visibility, Archived: *n.Archived, Fork: *n.Fork, Empty: *n.Empty}
			if string(n.Branch) != "null" {
				var branch struct {
					Name   string `json:"name"`
					Target struct {
						Kind string `json:"__typename"`
						OID  string `json:"oid"`
					} `json:"target"`
				}
				if json.Unmarshal(n.Branch, &branch) != nil || !validCensusBranch(branch.Name) || branch.Target.Kind != "Commit" || !censusSHA.MatchString(branch.Target.OID) {
					return unavailable("invalid default branch metadata")
				}
				if entry.Empty {
					return unavailable("contradictory empty repository metadata")
				}
				entry.DefaultBranch = branch.Name
				entry.DefaultSHA = branch.Target.OID
			}
			names[strings.ToLower(n.Name)] = true
			result.Repos = append(result.Repos, entry)
		}
		if len(result.Repos) > result.Expected {
			return unavailable("inventory count mismatch")
		}
		if !*r.PageInfo.Next {
			if len(result.Repos) != result.Expected {
				return unavailable("inventory count mismatch")
			}
			sort.Slice(result.Repos, func(i, j int) bool {
				return strings.ToLower(result.Repos[i].Name) < strings.ToLower(result.Repos[j].Name)
			})
			return result, nil
		}
		if len(r.Nodes) == 0 || len(result.Repos) >= result.Expected || r.PageInfo.Cursor == nil || *r.PageInfo.Cursor == "" || len(*r.PageInfo.Cursor) > 1024 || cursors[*r.PageInfo.Cursor] {
			return unavailable("invalid or repeated cursor")
		}
		cursor = *r.PageInfo.Cursor
		cursors[cursor] = true
	}
	return unavailable("page limit reached")
}

// Git ref names cannot contain control characters, traversal/lock components,
// or revision expressions. Reject malformed metadata before it reaches a report.
func validCensusBranch(s string) bool {
	if s == "" || len(s) > 1024 || strings.Contains(s, "..") || strings.Contains(s, "@{") || strings.HasSuffix(s, ".") {
		return false
	}
	for _, c := range s {
		if c <= 32 || c == 127 || strings.ContainsRune("~^:?*[\\", c) {
			return false
		}
	}
	for _, part := range strings.Split(s, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
