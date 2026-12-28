package gate

import (
	"strings"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
)

// ShouldForceFixOnReview reports whether the current review round reached the mandatory Fix-on-Review threshold.
func ShouldForceFixOnReview(gatesCfg config.GatesConfig, reviewRound int) bool {
	return gatesCfg.FixOnReviewAfterRounds > 0 && reviewRound >= gatesCfg.FixOnReviewAfterRounds
}

// ShouldEscalateToHuman reports whether consecutive rejections hit the escalation circuit-breaker.
func ShouldEscalateToHuman(gatesCfg config.GatesConfig, post *store.BoardPost) bool {
	if post == nil || gatesCfg.EscalateAfterRounds <= 0 {
		return false
	}
	return post.Type == "REVIEW" &&
		strings.EqualFold(strings.TrimSpace(post.Verdict), "CHANGES_REQUESTED") &&
		post.ReviewRound >= gatesCfg.EscalateAfterRounds
}
