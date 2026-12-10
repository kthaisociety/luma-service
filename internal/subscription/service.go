package subscription

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/kthaisociety/luma-service/internal/database"
	"github.com/kthaisociety/luma-service/internal/luma"
)

// Luma is what a registration needs from Luma. *luma.Client implements it.
type Luma interface {
	ListTiers(ctx context.Context) ([]luma.Tier, error)
	FindContactByEmail(ctx context.Context, email string) (luma.ContactMembership, error)
	AddMember(ctx context.Context, email, tierID string, answers []luma.MembershipAnswer) (luma.MembershipResult, error)
}

// Locker runs fn while holding a lock on key, across every instance (database.AdvisoryLocker).
type Locker interface {
	WithLock(ctx context.Context, key int64, fn func(ctx context.Context) error) error
}

// ErrBusy: the lock couldn't be taken in time, because another registration for the same email is
// still running. Nothing was written; retrying later is safe.
var ErrBusy = database.ErrLockTimeout

// Status is a successful outcome.
type Status string

const (
	// Registered: this call's add was followed by a read-back showing an approved Community membership
	// holding exactly the submitted answers.
	Registered Status = "registered"
	// AlreadyRegistered: the contact was already an approved Community member; nothing was written and
	// their answers weren't changed.
	AlreadyRegistered Status = "already_registered"
	// Pending: a Community membership exists but waits for approval or payment. AnswersSaved says whether
	// it holds the submitted answers (false for one that existed already).
	Pending Status = "pending"
	// Unconfirmed: Luma accepted the add, but the read-back couldn't show a Community membership with the
	// submitted answers: the contacts list leaves the contact out, the read-back failed, or the answers
	// differ. Not a confirmed registration, and not safe to repeat (see docs/api).
	Unconfirmed Status = "unconfirmed"
)

// Result is what a registration did. Nothing here says the person receives newsletters: Luma's API
// doesn't show that (docs/adr/0006).
type Result struct {
	Status Status
	// MembershipStatus is Luma's status when known (approved, pending, approved-pending-payment).
	MembershipStatus string
	// AnswersSaved: a read-back showed the membership holding exactly the submitted answers.
	AnswersSaved bool
}

// ConflictError is a 409: the email has a membership this service must not change.
type ConflictError struct{ Reason string }

func (e *ConflictError) Error() string { return "membership conflict: " + e.Reason }

// Service registers into the Community tier only.
type Service struct {
	Luma   Luma
	Locker Locker
	TierID string
}

// LockKey is the advisory lock for one normalized email. A hash, so no email reaches the database.
func LockKey(email string) int64 {
	sum := sha256.Sum256([]byte("luma-service/community-subscribe\x00" + email))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

// Register validates the request, then adds the membership at most once per call. Errors are
// *RequestError, *AnswerError, *SchemaError, *ConflictError, ErrBusy, luma.ErrOutcomeUnknown,
// luma.ErrRateLimited (wrapped) or another Luma error.
func (s *Service) Register(ctx context.Context, r Request) (Result, error) {
	email, err := CheckRequest(r)
	if err != nil {
		return Result{}, err
	}
	tiers, err := s.Luma.ListTiers(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("loading the community tier: %w", err)
	}
	var tier *luma.Tier
	for i := range tiers {
		if tiers[i].ID == s.TierID {
			tier = &tiers[i]
		}
	}
	if s.TierID == "" || tier == nil {
		return Result{}, &SchemaError{"the configured tier isn't on the calendar"}
	}
	if err := CheckTier(*tier); err != nil {
		return Result{}, err
	}
	answers, err := CheckAnswers(*tier, r.Answers)
	if err != nil {
		return Result{}, err
	}

	// Bounded, so a slow or rate-limiting Luma can't hold the lock and its database connection for long.
	ctx, cancel := context.WithTimeout(ctx, lockedTimeout)
	defer cancel()
	var res Result
	err = s.Locker.WithLock(ctx, LockKey(email), func(ctx context.Context) error {
		var err error
		res, err = s.registerLocked(ctx, email, answers)
		return err
	})
	return res, err
}

var (
	// lockedTimeout bounds a registration once validated: the lock wait plus every Luma call.
	lockedTimeout = 60 * time.Second
	// reconcileTimeout is the reconciliation lookup's own budget: it runs even when an add timed out.
	reconcileTimeout = 15 * time.Second
)

// verified reads the contact back after an add (whatever its outcome) and reports what Luma shows. A
// Community membership counts as this call's only with exactly the submitted answers.
func (s *Service) verified(after luma.ContactMembership, answers []luma.MembershipAnswer) (Result, error) {
	res, err := s.fromStatus(after.Status)
	if err != nil {
		return Result{}, err
	}
	if !answersMatch(answers, after.Answers) {
		return Result{Status: Unconfirmed, MembershipStatus: after.Status}, nil
	}
	if res.Status == AlreadyRegistered {
		res.Status = Registered
	}
	res.AnswersSaved = true
	return res, nil
}

// answersMatch: every submitted answer reads back with the same values, in any order. Values are compared
// exactly, as validated.
func answersMatch(sent []luma.MembershipAnswer, got []luma.Answer) bool {
	for _, a := range sent {
		i := slices.IndexFunc(got, func(g luma.Answer) bool { return g.QuestionID == a.QuestionID })
		if i < 0 {
			return false
		}
		want, have := slices.Clone(a.Values), slices.Clone(got[i].Values)
		slices.Sort(want)
		slices.Sort(have)
		if !slices.Equal(want, have) {
			return false
		}
	}
	return true
}

func (s *Service) registerLocked(ctx context.Context, email string, answers []luma.MembershipAnswer) (Result, error) {
	existing, err := s.Luma.FindContactByEmail(ctx, email)
	if err != nil {
		return Result{}, fmt.Errorf("looking the contact up: %w", err)
	}
	if res, done, err := s.fromExisting(existing); done || err != nil {
		return res, err
	}

	added, err := s.Luma.AddMember(ctx, email, s.TierID, answers)
	if errors.Is(err, luma.ErrOutcomeUnknown) {
		// Reconcile, never retry: the membership may exist. Its own context, so an add that timed out
		// can still be checked.
		log.Printf("subscription: add member: %v; reconciling", err)
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reconcileTimeout)
		defer cancel()
		after, lerr := s.Luma.FindContactByEmail(rctx, email)
		if lerr == nil && after.Found && after.TierID == s.TierID {
			if res, verr := s.verified(after, answers); verr == nil && res.AnswersSaved {
				return res, nil
			}
		}
		return Result{}, err
	}
	if err != nil {
		return Result{}, err
	}
	if added.Status == luma.StatusDeclined {
		return Result{}, &ConflictError{"Luma declined the membership"}
	}

	after, err := s.Luma.FindContactByEmail(ctx, email)
	switch {
	case err != nil:
		log.Printf("subscription: reading back membership %s: %v", added.MembershipID, err)
		return Result{Status: Unconfirmed, MembershipStatus: added.Status}, nil
	case !after.Found:
		return Result{Status: Unconfirmed, MembershipStatus: added.Status}, nil
	case after.TierID != s.TierID:
		// Luma said yes, yet the contact isn't a Community member: never report that as success.
		log.Printf("subscription: membership %s answered %s but reads back in another or no tier", added.MembershipID, added.Status)
		return Result{}, fmt.Errorf("%w: read-back shows another or no tier", luma.ErrOutcomeUnknown)
	}
	// A status that moved on (e.g. pending, then approved) is reported as it reads back now.
	return s.verified(after, answers)
}

// fromExisting decides without writing when the contact already has a membership. done is false when
// Luma shows none, which isn't proof there's none (luma.ContactMembership).
func (s *Service) fromExisting(c luma.ContactMembership) (Result, bool, error) {
	if !c.Found || c.TierID == "" {
		return Result{}, false, nil
	}
	if c.TierID != s.TierID {
		// One membership per contact on Luma's read side: adding could move them out of their tier.
		return Result{}, true, &ConflictError{"the email belongs to another tier"}
	}
	res, err := s.fromStatus(c.Status)
	return res, true, err
}

func (s *Service) fromStatus(status string) (Result, error) {
	switch status {
	case luma.StatusApproved:
		return Result{Status: AlreadyRegistered, MembershipStatus: status}, nil
	case luma.StatusPending, luma.StatusPendingPayment:
		return Result{Status: Pending, MembershipStatus: status}, nil
	case luma.StatusDeclined:
		return Result{}, &ConflictError{"the Community membership was declined"}
	}
	return Result{}, fmt.Errorf("%w: unknown membership status %q", luma.ErrOutcomeUnknown, status)
}
