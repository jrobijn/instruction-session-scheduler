package server

import (
	"strconv"
	"strings"
)

// Decision logs: the JSON in invitations.decision_log that explains why a student was invited.
// Store them with encodeJSON.

type decisionTrigger string

const (
	triggerBatchSchedule decisionTrigger = "batch_schedule"
	triggerReplacement   decisionTrigger = "replacement"
)

// candidateLog is what every decision log records.
type candidateLog struct {
	Trigger              decisionTrigger `json:"trigger"`
	LastTurnAt           *string         `json:"last_turn_at"`
	InviteNext           bool            `json:"invite_next"`
	CandidateRank        int             `json:"candidate_rank"`
	CandidatesConsidered int             `json:"candidates_considered"`
	GroupName            string          `json:"group_name"`
	GroupColor           string          `json:"group_color"`
	PreferredTimeslots   []string        `json:"preferred_timeslots"`
	PreferredDays        []int           `json:"preferred_days"`
	BuddyPulledUpBy      string          `json:"buddy_pulled_up_by"` // name, if any
}

// batchLog is the decision log of an invitation made by generating a schedule.
type batchLog struct {
	candidateLog
	GroupQuota      string `json:"group_quota"`
	Overflow        bool   `json:"overflow"`
	BuddyPlacedNear string `json:"buddy_placed_near"` // name, if any
}

// replacementLog is the decision log of an invitation for a vacated spot.
type replacementLog struct {
	candidateLog
	ReplacedStudent   string `json:"replaced_student"`
	ReplacementReason string `json:"replacement_reason"` // the vacated status, or "vacated"
	SameGroupMatch    bool   `json:"same_group_match"`
}

// preferredDays lists the student's preferred club days; nil (null in the log) if they cover
// every club day.
func preferredDays(studentDays, clubDays string) []int {
	if studentDays == "" {
		return nil
	}

	club := map[int]bool{}
	for _, d := range strings.Split(clubDays, "|") {
		if n, err := strconv.Atoi(strings.TrimSpace(d)); err == nil {
			club[n] = true
		}
	}

	out := []int{}
	for _, d := range strings.Split(studentDays, "|") {
		if n, err := strconv.Atoi(strings.TrimSpace(d)); err == nil && club[n] {
			out = append(out, n)
		}
	}
	if len(out) >= len(club) {
		return nil
	}

	return out
}
