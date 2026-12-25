package scanner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func censusPage(total int, next bool, cursor string, nodes ...string) []byte {
	return fmt.Appendf(nil, `{"data":{"organization":{"login":"Example","repositories":{"totalCount":%d,"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}}}`, total, next, cursor, strings.Join(nodes, ","))
}
func censusNode(name string) string {
	return fmt.Sprintf(`{"nameWithOwner":%q,"visibility":"PRIVATE","isArchived":false,"isFork":false,"isEmpty":false,"defaultBranchRef":{"name":"trunk","target":{"__typename":"Commit","oid":"abc123abc123abc123abc123abc123abc123abcd"}}}`, name)
}
func TestOrgCensusPagination(t *testing.T) {
	first, second := censusPage(2, true, "next", censusNode("Example/a")), censusPage(2, false, "end", censusNode("Example/b"))
	calls := 0
	got, err := listOrgRepos(t.Context(), "Example", func(_ context.Context, org, cursor string) ([]byte, error) {
		calls++
		if org != "Example" {
			t.Fatal("wrong org")
		}
		if calls == 1 && cursor == "" {
			return first, nil
		}
		if calls == 2 && cursor == "next" {
			return second, nil
		}
		t.Fatal("unexpected cursor")
		return nil, nil
	})
	if err != nil || got.Expected != 2 || len(got.Repos) != 2 || got.Repos[1].DefaultBranch != "trunk" || calls != 2 {
		t.Fatalf("census: %+v %v calls %d", got, err, calls)
	}
}
func TestOrgCensusRejectsIncomplete(t *testing.T) {
	a := censusNode("Example/a")
	cases := map[string][][]byte{
		"duplicate name": {censusPage(2, true, "next", a), censusPage(2, false, "end", censusNode("Example/A"))},
		"wrong owner":    {censusPage(1, false, "end", censusNode("Other/a"))},
		"count mismatch": {censusPage(2, false, "end", a)},
		"cycle":          {censusPage(3, true, "next", a), censusPage(3, true, "next", censusNode("Example/b"))},
		"count drift":    {censusPage(2, true, "next", a), censusPage(3, false, "end", censusNode("Example/b"))},
		"missing flags":  {censusPage(1, false, "end", `{"nameWithOwner":"Example/a","visibility":"PRIVATE"}`)},
		"graphql errors": {[]byte(`{"errors":[{"message":"SECRET_RAW"}],"data":null}`)},
		"invalid ref":    {censusPage(1, false, "end", strings.Replace(censusNode("Example/a"), "trunk", "../secret", 1))},
		"malformed":      {[]byte(`{"data":`)},
	}
	for name, pages := range cases {
		t.Run(name, func(t *testing.T) {
			i := 0
			got, err := listOrgRepos(t.Context(), "Example", func(_ context.Context, _, _ string) ([]byte, error) {
				if i >= len(pages) {
					return nil, errors.New("unexpected extra call SECRET_RAW")
				}
				p := pages[i]
				i++
				return p, nil
			})
			if err == nil || len(got.Repos) != 0 || strings.Contains(err.Error(), "SECRET_RAW") {
				t.Fatalf("accepted or leaked: %+v %v", got, err)
			}
		})
	}
}
