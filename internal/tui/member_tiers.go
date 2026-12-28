package tui

import (
	"sort"
	"strings"

	"github.com/wanyakun/hive/internal/store"
)

type memberTier int

const (
	tierNormal memberTier = iota
	tierAbnormal
	tierRetired
)

func isCoordMember(m store.Member) bool {
	return strings.EqualFold(strings.TrimSpace(m.Role), "coordinator") ||
		strings.EqualFold(strings.TrimSpace(m.Name), "coord")
}

func isRetiredMember(m store.Member) bool {
	switch strings.ToLower(strings.TrimSpace(m.State)) {
	case "killed", "retired":
		return true
	default:
		return false
	}
}

func isAbnormalMember(m store.Member) bool {
	st := strings.ToLower(strings.TrimSpace(m.State))
	reason := strings.ToLower(strings.TrimSpace(m.StateReason))
	switch st {
	case "failed", "error", "blocked", "needs_human":
		return true
	case "hibernated", "paused":
		return reason == "quota_exhausted" || reason == "ttl_expired_dirty"
	default:
		return false
	}
}

func memberDisplayTier(m store.Member) memberTier {
	if isRetiredMember(m) {
		return tierRetired
	}
	if isAbnormalMember(m) {
		return tierAbnormal
	}
	return tierNormal
}

func roleSortRank(role string) int {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "coordinator":
		return 0
	case "worker":
		return 1
	case "verifier":
		return 2
	default:
		return 3
	}
}

func memberDisplayLess(a, b store.Member) bool {
	ta := memberDisplayTier(a)
	tb := memberDisplayTier(b)
	if ta != tb {
		return ta < tb
	}
	if ta == tierNormal {
		ca := isCoordMember(a)
		cb := isCoordMember(b)
		if ca != cb {
			return ca
		}
		ra := roleSortRank(a.Role)
		rb := roleSortRank(b.Role)
		if ra != rb {
			return ra < rb
		}
	}
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt < b.CreatedAt
	}
	return a.Name < b.Name
}

// SortMembersForDisplay stably orders session members into 3 tiers matching Hive Desktop:
//  0. Normal active members (coord first, then worker -> verifier -> others, CreatedAt ASC, Name ASC)
//  1. Abnormal members (failed/error/blocked/needs_human or quota_exhausted/ttl_expired_dirty, CreatedAt ASC, Name ASC)
//  2. Retired members (killed/retired, CreatedAt ASC, Name ASC)
func SortMembersForDisplay(members []store.Member) []store.Member {
	if len(members) <= 1 {
		out := make([]store.Member, len(members))
		copy(out, members)
		return out
	}
	out := make([]store.Member, len(members))
	copy(out, members)
	sort.SliceStable(out, func(i, j int) bool {
		return memberDisplayLess(out[i], out[j])
	})
	return out
}

// activeMemberCounts returns (workingCount, nonRetiredTotal) excluding retired members from both counts.
func activeMemberCounts(members []store.Member) (working, nonRetired int) {
	for _, mem := range members {
		if isRetiredMember(mem) {
			continue
		}
		nonRetired++
		if strings.EqualFold(strings.TrimSpace(mem.State), "working") {
			working++
		}
	}
	return working, nonRetired
}
