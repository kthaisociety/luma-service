package subscription

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/luma"
)

// fakeLuma answers lookups from a script, one per call, and records adds.
type fakeLuma struct {
	tiers    []luma.Tier
	tiersErr error
	lookups  []luma.ContactMembership
	lookErrs []error
	addRes   luma.MembershipResult
	addErr   error

	mu       sync.Mutex
	nLookups int
	adds     []string // tier IDs
}

func (f *fakeLuma) ListTiers(context.Context) ([]luma.Tier, error) { return f.tiers, f.tiersErr }

func (f *fakeLuma) FindContactByEmail(context.Context, string) (luma.ContactMembership, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.nLookups
	f.nLookups++
	var c luma.ContactMembership
	var err error
	if i < len(f.lookups) {
		c = f.lookups[i]
	}
	if i < len(f.lookErrs) {
		err = f.lookErrs[i]
	}
	return c, err
}

func (f *fakeLuma) AddMember(_ context.Context, _, tierID string, _ []luma.MembershipAnswer) (luma.MembershipResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, tierID)
	return f.addRes, f.addErr
}

// MemLocker is a single-process stand-in for database.AdvisoryLocker.
type MemLocker struct {
	mu    sync.Mutex
	locks map[int64]*sync.Mutex
}

func (l *MemLocker) WithLock(ctx context.Context, key int64, fn func(ctx context.Context) error) error {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[int64]*sync.Mutex{}
	}
	m := l.locks[key]
	if m == nil {
		m = &sync.Mutex{}
		l.locks[key] = m
	}
	l.mu.Unlock()
	m.Lock()
	defer m.Unlock()
	return fn(ctx)
}

func service(f *fakeLuma) *Service {
	if f.tiers == nil {
		f.tiers = []luma.Tier{{ID: "tier-members", AccessType: "free"}, communityTier()}
	}
	return &Service{Luma: f, Locker: &MemLocker{}, TierID: "tier-community"}
}

// saved is validRequest's answers as Luma reads them back once saved.
var saved = []luma.Answer{
	{QuestionID: "9wix9hco", Values: []string{"Female"}},
	{QuestionID: "gnkczeuz", Values: []string{"Cybersecurity & AI Safety Engineering", "Machine Learning"}}, // any order
	{QuestionID: "3sktiffj", Values: []string{"2028"}},
}

var (
	notFound    = luma.ContactMembership{}
	inCommunity = func(status string) luma.ContactMembership {
		return luma.ContactMembership{Found: true, UserID: "u", TierID: "tier-community", Status: status, Answers: saved}
	}
	withAnswers   = func(c luma.ContactMembership, a []luma.Answer) luma.ContactMembership { c.Answers = a; return c }
	approvedAdd   = luma.MembershipResult{MembershipID: "m", Status: luma.StatusApproved}
	membersTierer = luma.ContactMembership{Found: true, UserID: "u", TierID: "tier-members", Status: luma.StatusApproved}
)

func TestRegisterAddsThenConfirms(t *testing.T) {
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, inCommunity("approved")}, addRes: approvedAdd}

	res, err := service(f).Register(context.Background(), validRequest())

	require.NoError(t, err)
	assert.Equal(t, Result{Status: Registered, MembershipStatus: "approved", AnswersSaved: true}, res)
	assert.Equal(t, []string{"tier-community"}, f.adds, "only ever the configured tier")
}

func TestRegisterNeverWritesForAnInvalidRequestOrTier(t *testing.T) {
	f := &fakeLuma{}
	r := validRequest()
	r.Answers = r.Answers[:1]
	_, err := service(f).Register(context.Background(), r)
	var ansErr *AnswerError
	assert.ErrorAs(t, err, &ansErr)

	r = validRequest()
	r.NewsletterConsent = nil
	_, err = service(f).Register(context.Background(), r)
	var reqErr *RequestError
	assert.ErrorAs(t, err, &reqErr)

	paid := communityTier()
	paid.AccessType = "payment-recurring"
	var schemaErr *SchemaError
	_, err = service(&fakeLuma{tiers: []luma.Tier{paid}}).Register(context.Background(), validRequest())
	assert.ErrorAs(t, err, &schemaErr, "never skips payment")
	_, err = service(&fakeLuma{tiers: []luma.Tier{{ID: "other", AccessType: "free"}}}).Register(context.Background(), validRequest())
	assert.ErrorAs(t, err, &schemaErr, "the configured tier is missing")
	_, err = service(&fakeLuma{tiersErr: errors.New("down")}).Register(context.Background(), validRequest())
	assert.Error(t, err)

	assert.Empty(t, f.adds)
	assert.Zero(t, f.nLookups)
}

func TestRegisterLeavesExistingMembershipsAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		existing luma.ContactMembership
		want     Status
		conflict bool
	}{
		"approved community": {inCommunity("approved"), AlreadyRegistered, false},
		"pending community":  {inCommunity("pending"), Pending, false},
		"awaiting payment":   {inCommunity("approved-pending-payment"), Pending, false},
		"declined community": {inCommunity("declined"), "", true},
		"members tier":       {membersTierer, "", true},
	} {
		f := &fakeLuma{lookups: []luma.ContactMembership{tc.existing}}
		res, err := service(f).Register(context.Background(), validRequest())
		if tc.conflict {
			var c *ConflictError
			assert.ErrorAs(t, err, &c, name)
		} else {
			require.NoError(t, err, name)
			assert.Equal(t, tc.want, res.Status, name)
		}
		assert.Empty(t, f.adds, "%s: nothing written", name)
	}
}

func TestRegisterWithoutReadBackIsUnconfirmed(t *testing.T) {
	// Not on the contacts list before or after: e.g. an unsubscribed contact Luma leaves out.
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, notFound}, addRes: approvedAdd}
	res, err := service(f).Register(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, Result{Status: Unconfirmed, MembershipStatus: "approved"}, res)

	f = &fakeLuma{lookups: []luma.ContactMembership{notFound}, lookErrs: []error{nil, errors.New("down")}, addRes: approvedAdd}
	res, err = service(f).Register(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, Unconfirmed, res.Status, "a failed read-back is unconfirmed, not registered")
}

func TestRegisterReadBackThatDisagreesIsUnknown(t *testing.T) {
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, membersTierer}, addRes: approvedAdd}
	_, err := service(f).Register(context.Background(), validRequest())
	assert.ErrorIs(t, err, luma.ErrOutcomeUnknown)
}

func TestRegisterPendingAndDeclinedAdds(t *testing.T) {
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, inCommunity("pending")}, addRes: luma.MembershipResult{MembershipID: "m", Status: "pending"}}
	res, err := service(f).Register(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, Result{Status: Pending, MembershipStatus: "pending", AnswersSaved: true}, res)

	f = &fakeLuma{lookups: []luma.ContactMembership{notFound}, addRes: luma.MembershipResult{MembershipID: "m", Status: "declined"}}
	_, err = service(f).Register(context.Background(), validRequest())
	var c *ConflictError
	assert.ErrorAs(t, err, &c)
}

func TestAmbiguousAddIsReconciledNotRetried(t *testing.T) {
	unknown := fmt.Errorf("%w: status 500", luma.ErrOutcomeUnknown)

	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, inCommunity("approved")}, addErr: unknown}
	res, err := service(f).Register(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, Registered, res.Status, "the read-back shows the add worked")
	assert.Len(t, f.adds, 1)

	f = &fakeLuma{lookups: []luma.ContactMembership{notFound, notFound}, addErr: unknown}
	_, err = service(f).Register(context.Background(), validRequest())
	assert.ErrorIs(t, err, luma.ErrOutcomeUnknown)
	assert.Len(t, f.adds, 1, "never a second add")
}

func TestRateLimitedAddIsPassedOn(t *testing.T) {
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound}, addErr: &luma.RateLimitedError{RetryAfter: "60"}}
	_, err := service(f).Register(context.Background(), validRequest())
	var rl *luma.RateLimitedError
	assert.ErrorAs(t, err, &rl)
}

func TestLockKeyIsPerNormalizedEmail(t *testing.T) {
	assert.Equal(t, LockKey(NormalizeEmail(" Jane@Example.com")), LockKey("jane@example.com"))
	assert.NotEqual(t, LockKey("jane@example.com"), LockKey("john@example.com"))
}

func TestRegisterOnlyCountsTheSubmittedAnswers(t *testing.T) {
	// Luma accepted, but the membership reads back with other answers (e.g. one that was hidden before
	// and kept its own): not registered, and no claim the answers were saved.
	other := withAnswers(inCommunity("approved"), []luma.Answer{{QuestionID: "9wix9hco", Values: []string{"Male"}}})
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, other}, addRes: approvedAdd}
	res, err := service(f).Register(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, Result{Status: Unconfirmed, MembershipStatus: "approved"}, res)

	missing := withAnswers(inCommunity("approved"), saved[:2])
	f = &fakeLuma{lookups: []luma.ContactMembership{notFound, missing}, addRes: approvedAdd}
	res, err = service(f).Register(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, Unconfirmed, res.Status, "an answer missing on read-back")
}

func TestExistingMembersAreNeverReportedAsUpdated(t *testing.T) {
	for _, status := range []string{"approved", "pending"} {
		f := &fakeLuma{lookups: []luma.ContactMembership{withAnswers(inCommunity(status), nil)}}
		res, err := service(f).Register(context.Background(), validRequest())
		require.NoError(t, err)
		assert.False(t, res.AnswersSaved, status)
		assert.Empty(t, f.adds, status)
	}
}

func TestReadBackStatusThatMovedOnIsReportedAsItIs(t *testing.T) {
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, inCommunity("approved")},
		addRes: luma.MembershipResult{MembershipID: "m", Status: "pending"}}
	res, err := service(f).Register(context.Background(), validRequest())
	require.NoError(t, err)
	assert.Equal(t, Result{Status: Registered, MembershipStatus: "approved", AnswersSaved: true}, res, "pending, then approved")
}

func TestAmbiguousAddWithOtherAnswersStaysUnknown(t *testing.T) {
	other := withAnswers(inCommunity("approved"), []luma.Answer{{QuestionID: "9wix9hco", Values: []string{"Male"}}})
	f := &fakeLuma{lookups: []luma.ContactMembership{notFound, other}, addErr: fmt.Errorf("%w: 500", luma.ErrOutcomeUnknown)}
	_, err := service(f).Register(context.Background(), validRequest())
	assert.ErrorIs(t, err, luma.ErrOutcomeUnknown, "a membership exists, but nothing shows it's this call's")
	assert.Len(t, f.adds, 1)
}

// timeoutLuma's add outlives the caller's deadline; the reconciliation must still run.
type timeoutLuma struct{ fakeLuma }

func (f *timeoutLuma) AddMember(ctx context.Context, _, _ string, _ []luma.MembershipAnswer) (luma.MembershipResult, error) {
	<-ctx.Done()
	f.mu.Lock()
	f.adds = append(f.adds, "tier-community")
	f.mu.Unlock()
	return luma.MembershipResult{}, fmt.Errorf("%w: timed out", luma.ErrOutcomeUnknown)
}

func (f *timeoutLuma) FindContactByEmail(ctx context.Context, e string) (luma.ContactMembership, error) {
	if err := ctx.Err(); err != nil {
		return luma.ContactMembership{}, err
	}
	return f.fakeLuma.FindContactByEmail(ctx, e)
}

func TestAnAddThatTimesOutIsStillReconciled(t *testing.T) {
	old := lockedTimeout
	lockedTimeout = 50 * time.Millisecond
	t.Cleanup(func() { lockedTimeout = old })
	f := &timeoutLuma{fakeLuma{tiers: []luma.Tier{communityTier()}, lookups: []luma.ContactMembership{notFound, inCommunity("approved")}}}
	s := &Service{Luma: f, Locker: &MemLocker{}, TierID: "tier-community"}

	res, err := s.Register(context.Background(), validRequest())

	require.NoError(t, err)
	assert.Equal(t, Registered, res.Status)
	assert.Len(t, f.adds, 1)
}
