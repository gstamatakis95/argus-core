// Package alerts tells the right person when something they rely on stops being true. Three things raise an alert:
//
//   - contradiction: a fact was retired because a newer source denies or replaces it, or two sources disagree and
//     nobody can order them (an open contradiction review item that needs a decision).
//   - expiry: a fact's stated end has passed, or will pass within a person's notice period.
//   - change: something about an entity a person watches changed: a value was replaced, corrected, added or
//     withdrawn, or the entity was renamed, moved to another class or merged.
//
// Watchers (of the entity, its class, the property or the fact) are told, and so are whoever confirmed or edited a
// fact that ended, whoever has it assigned and, for contradictions and expiry, the owner of the entity's class.
// Nobody is told about their own change, and every alert says why the person got it.
//
// Nothing in the write path knows about alerts: Scan reads the knowledge domain's version log from where the last
// scan stopped and compares each new version of a fact or an entity with the one before it. Open contradictions
// and end dates are states, so they are checked on every scan. A scan is idempotent (one alert per person and
// event) and calls no model. What it found is delivered first. Only then are ended facts closed and the place in the
// log moved, so a scan that fails half way is done again by the next one.
package alerts

import (
	"context"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// Kinds are the alert kinds.
var Kinds = []string{"contradiction", "expiry", "change"}

// kindOf is the kind of each event.
var kindOf = map[string]string{"retired": "contradiction", "conflict": "contradiction", "expired": "expiry",
	"expiring": "expiry", "replaced": "change", "ended": "change", "added": "change", "removed": "change",
	"corrected": "change", "restored": "change", "dated": "change", "renamed": "change", "retyped": "change",
	"merged": "change"}

// endsAFact are the events reviewers, assignees and owners hear about.
var endsAFact = map[string]bool{"retired": true, "conflict": true, "expired": true, "expiring": true,
	"replaced": true, "ended": true, "removed": true}

// entityEvents are the events about an entity rather than one of its facts.
var entityEvents = map[string]bool{"renamed": true, "retyped": true, "merged": true}

const (
	// maxSoon is the longest notice period in days.
	maxSoon = 60
	// expiredReason is the reason on the version that closes a fact whose end passed.
	expiredReason = "expired: its stated end date passed"
	// cursorKey is where the last scan stopped on the transaction axis.
	cursorKey = "alerts.cursor"
	// author is who the expiry sweep writes as.
	author = "alerts"
)

// Options are the seams of the alerts domain.
type Options struct {
	Knowledge *knowledge.Knowledge
	Team      Team
}

// Alerts is the alerts domain bound to one scope.
type Alerts struct {
	st   *store.Store
	k    *knowledge.Knowledge
	team Team
	sh   *sharedState
}

// sharedState is what the domain keeps for every scope of the process, and the clock.
type sharedState struct {
	mu     sync.Mutex
	scopes map[scope.Scope]*scanning
	clock  func() string
}

// newShared is the state of a domain that has scanned nothing yet.
func newShared() *sharedState {
	return &sharedState{scopes: map[scope.Scope]*scanning{}, clock: bitemporal.Today}
}

// scanning is what the scans of one scope share. mu is held during a scan, so a scan that waits for a slow write holds
// up its own scope only.
type scanning struct {
	mu   sync.Mutex
	last seen
	log  store.Patience
}

// of returns what the scans of a scope share.
func (s *sharedState) of(sc scope.Scope) *scanning {
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.scopes[sc]
	if x == nil {
		x = &scanning{}
		s.scopes[sc] = x
	}
	return x
}

// seen is what the last whole scan of a scope looked at: the stamp from before it and the next stated end, when the
// graph changes without a write.
type seen struct {
	stamp string
	due   string
}

// Open makes the alerts domain over its database for one scope. Knowledge is required. A nil Team gets memTeam.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Alerts, error) {
	st, err := store.Open(ctx, d, s, tables...)
	if err != nil {
		return nil, err
	}
	k := o.Knowledge
	if k != nil {
		if k, err = k.For(ctx, s); err != nil {
			return nil, err
		}
	}
	t := o.Team
	if t == nil {
		t = newMemTeam()
	}
	return &Alerts{st: st, k: k, team: t, sh: newShared()}, nil
}

// For returns the same domain bound to another scope.
func (a *Alerts) For(ctx context.Context, s scope.Scope) (*Alerts, error) {
	if s == a.st.Scope() {
		return a, nil
	}
	st, err := a.st.For(ctx, s)
	if err != nil {
		return nil, err
	}
	k, err := a.k.For(ctx, s)
	if err != nil {
		return nil, err
	}
	out := *a
	out.st, out.k = st, k
	return &out, nil
}

// Store is the alerts store.
func (a *Alerts) Store() *store.Store {
	return a.st
}

// Team is the team port in use.
func (a *Alerts) Team() Team {
	return a.team
}
