package migration

import (
	"slices"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

const (
	openCluster = "open"
	distinct    = "distinct"
	exclude     = "exclude"
	keepOne     = "keep_one"
	pending     = "pending"
	skipped     = "skipped"
)

// Cluster groups rows connected by corroborated name matches.
type Cluster struct {
	ID     int    `json:"cluster"`
	Rows   []int  `json:"rows"`
	Score  int    `json:"score"`
	Status string `json:"status"`
}

// Resolution names the rows to exclude or the single row to keep.
type Resolution struct {
	Source   string `json:"source"`
	Cluster  int    `json:"cluster"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Rows     []int  `json:"rows"`
}

func (r Resolution) skippedRows(members []int) ([]int, error) {
	selected := map[int]bool{}
	for _, n := range r.Rows {
		if selected[n] || !slices.Contains(members, n) {
			return nil, domain.ErrBadRequest
		}
		selected[n] = true
	}
	switch r.Decision {
	case distinct:
		if len(selected) == 0 && strings.TrimSpace(r.Reason) != "" {
			return nil, nil
		}
	case exclude:
		if len(selected) > 0 {
			return r.Rows, nil
		}
	case keepOne:
		if len(selected) == 1 {
			return slices.DeleteFunc(slices.Clone(members), func(n int) bool { return selected[n] }), nil
		}
	}
	return nil, domain.ErrBadRequest
}

func (r batchRow) key() string {
	if k := strings.TrimSpace(r.RowKey); k != "" {
		return k
	}
	return strconv.Itoa(r.Row)
}

func repeatedIssues(issues []PreviewIssue) map[int][]PreviewIssue {
	out := map[int][]PreviewIssue{}
	for _, v := range issues {
		if v.Reason == ReasonDuplicateInBatch {
			out[v.Row] = append(out[v.Row], v)
		}
	}
	return out
}

// Compare only rows sharing nonempty evidence. Merge connected pairs, so
// a bridge between two groups cannot lead to contradictory decisions.
func clusters(pack *countrypack.Pack, rows []batchRow, issues []PreviewIssue) []Cluster {
	repeated := repeatedIssues(issues)
	groups := map[int]*Cluster{}
	buckets := map[string][]batchRow{}
	for _, row := range rows {
		if len(repeated[row.Row]) > 0 {
			continue
		}
		groups[row.Row] = &Cluster{Rows: []int{row.Row}, Status: openCluster}
		for _, key := range evidence(row) {
			for _, other := range buckets[key] {
				mergePair(pack, groups, row, other)
			}
			buckets[key] = append(buckets[key], row)
		}
	}
	var result []Cluster
	for _, row := range rows {
		c := groups[row.Row]
		if c != nil && len(c.Rows) > 1 && c.ID == 0 {
			c.ID = len(result) + 1
			slices.Sort(c.Rows)
			result = append(result, *c)
		}
	}
	return result
}

func evidence(row batchRow) []string {
	var keys []string
	for i, value := range []string{derefTrim(row.BirthDate), strings.ToUpper(derefTrim(row.CompanyNumber)), duplicate.NormalizeName(derefTrim(row.Address))} {
		if value != "" {
			keys = append(keys, strconv.Itoa(i)+":"+value)
		}
	}
	return keys
}

func mergePair(pack *countrypack.Pack, groups map[int]*Cluster, a, b batchRow) {
	left, right := groups[a.Row], groups[b.Row]
	if left == right {
		return
	}
	match := duplicate.ScoreNames(pack, duplicate.Names{OfficialName: derefTrim(a.OfficialName)}, duplicate.Names{OfficialName: derefTrim(b.OfficialName)})
	if !match.Matched {
		return
	}
	if len(left.Rows) < len(right.Rows) {
		left, right = right, left
	}
	left.Score = max(left.Score, right.Score, match.Score)
	left.Rows = append(left.Rows, right.Rows...)
	for _, n := range right.Rows {
		groups[n] = left
	}
}
