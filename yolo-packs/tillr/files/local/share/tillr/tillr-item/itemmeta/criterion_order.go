package itemmeta

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
)

// CriterionOrderSQL returns a SQLite ORDER BY expression sorting c<N> criteria numerically
// (c1, c2, ..., c10, c16) followed by non-c<N> criterion IDs in lexical order.
func CriterionOrderSQL(col string) string {
	if col == "" {
		col = "criterion_id"
	}
	return fmt.Sprintf(
		"CASE WHEN %s GLOB 'c[0-9]*' AND SUBSTR(%s, 2) NOT GLOB '*[^0-9]*' THEN 0 ELSE 1 END, "+
			"CASE WHEN %s GLOB 'c[0-9]*' AND SUBSTR(%s, 2) NOT GLOB '*[^0-9]*' THEN CAST(SUBSTR(%s, 2) AS INTEGER) ELSE 0 END, %s",
		col, col, col, col, col, col,
	)
}

func ParseCriterionNum(id string) (int, bool) {
	if len(id) < 2 || id[0] != 'c' {
		return 0, false
	}
	for i := 1; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(id[1:])
	if err != nil {
		return 0, false
	}
	return n, true
}

// CompareCriterionID orders c<N> criterion IDs numerically and non-c<N> IDs lexically after them.
func CompareCriterionID(a, b string) int {
	na, oka := ParseCriterionNum(a)
	nb, okb := ParseCriterionNum(b)
	if oka != okb {
		if oka {
			return -1
		}
		return 1
	}
	if oka && na != nb {
		return cmp.Compare(na, nb)
	}
	return cmp.Compare(a, b)
}

// SortCriteria sorts items in place by natural c<N> criterion ID order.
func SortCriteria[T any](items []T, id func(T) string) {
	slices.SortStableFunc(items, func(a, b T) int {
		return CompareCriterionID(id(a), id(b))
	})
}
