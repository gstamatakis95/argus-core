// Tests of usernames and passwords: whom a username belongs to, the sessions a new password ends, and the queue in
// front of the slow hash.

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
)

// maria adds somebody to a workspace with the username maria and returns their id.
func (h *harness) maria(tenant, name string) (string, error) {
	r, err := h.client.AddMember(context.Background(), as(h, boss, &accessv1.AddMemberRequest{Tenant: tenant,
		Name: name, Role: "viewer", Username: "maria", Password: "x"}))
	if err != nil {
		return "", err
	}
	return r.Msg.GetMember().GetUser().GetId(), nil
}

// TestAUsernameIsFreeAgain checks a username can be given again once whoever had it is in no workspace, and that their
// session ends.
func TestAUsernameIsFreeAgain(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.svc.Passwords = true
		h.workspace()
		must(h.client.CreateWorkspace(ctx, as(h, boss, &accessv1.CreateWorkspaceRequest{Name: "Globex"})))
		first := must(h.maria("acme", "Maria"))
		session := must(h.svc.PasswordSession(ctx, "maria", "x", time.Hour))
		must(h.client.RemoveMember(ctx, as(h, boss, &accessv1.RemoveMemberRequest{Tenant: "acme", UserId: first})))
		if _, err := h.svc.bySession(ctx, session); err == nil {
			t.Error("the session of somebody who was removed goes on")
		}
		must(h.maria("globex", "Maria"))
		_, err := h.maria("acme", "Maria Two")
		code(t, err, connect.CodeAlreadyExists)
		must(h.client.DeleteWorkspace(ctx, as(h, boss, &accessv1.DeleteWorkspaceRequest{Tenant: "globex",
			Confirm: "globex"})))
		must(h.maria("acme", "Maria Two"))
	})
}

// TestAnAgentGetsNoPassword checks nobody gives an agent a password after it was added either.
func TestAnAgentGetsNoPassword(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		h.svc.Passwords = true
		h.workspace()
		bot, _ := h.add("agent", "Bot", "editor")
		_, err := h.client.SetPassword(context.Background(), as(h, boss, &accessv1.SetPasswordRequest{Tenant: "acme",
			UserId: bot, Username: "bot", Password: "x"}))
		code(t, err, connect.CodeInvalidArgument)
	})
}

// TestAFirstPasswordEndsSessions checks whoever came in with admin and admin is out once there is a real password.
func TestAFirstPasswordEndsSessions(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.svc.Passwords = true
		must(h.svc.FirstAdmin(ctx, ""))
		session := must(h.svc.PasswordSession(ctx, StandardName, StandardPassword, time.Hour))
		if _, err := h.svc.bySession(ctx, session); err != nil {
			t.Fatal(err)
		}
		must(h.svc.FirstAdmin(ctx, "a-real-secret"))
		if _, err := h.svc.bySession(ctx, session); err == nil {
			t.Error("the session made with admin and admin goes on")
		}
	})
}

// TestTheQueueOfPasswordsEnds checks callers who left hold up nobody, and that a queue that is full sends people away.
func TestTheQueueOfPasswordsEnds(t *testing.T) {
	var d desk
	d.open()
	for range maxHashing {
		d.seats <- struct{}{}
	}
	ctx, leave := context.WithCancel(t.Context())
	done := make(chan error, maxWaiting)
	for i := range maxWaiting {
		go func() {
			_, err := d.compare(ctx, fmt.Sprint("stranger", i), "", "x")
			done <- err
		}()
	}
	for len(d.queue) < maxWaiting {
		time.Sleep(time.Millisecond)
	}
	for range maxHashing {
		d.queue <- struct{}{}
	}
	if _, err := d.compare(t.Context(), "maria", "", "x"); !errors.Is(err, errBusy) {
		t.Errorf("one more than may wait got %v", err)
	}
	leave()
	for range maxWaiting {
		if err := <-done; !errors.Is(err, errBusy) {
			t.Errorf("a caller who left got %v", err)
		}
	}
	for range maxHashing {
		<-d.seats
		<-d.queue
	}
	hash := must(hashPassword("x"))
	if right, err := d.compare(t.Context(), "maria", hash, "x"); !right || err != nil {
		t.Errorf("the right password after the crowd: %v %v", right, err)
	}
}
