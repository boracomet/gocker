package auth

import (
	"context"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestRunCleansUpAndEnds(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	e.exec(`INSERT INTO password_resets (token_hash, user_id, expires_at) VALUES ('old', 'ayse', 1), ('new', 'ayse', ?)`, e.clock.now().Add(time.Hour).UnixMilli())
	e.visitor().want(400, "bad_credentials", "POST", "/auth/login", obj{"email": p.email, "password": "nope"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.s.Run(ctx); close(done) }()
	for deadline := time.Now().Add(3 * time.Second); e.scan(`SELECT count(*) FROM password_resets`) != 1; {
		if time.Now().After(deadline) {
			t.Fatal("expired rows were not removed")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not end")
	}
	// Run waits for work that was still going on.
	if n := e.scan(`SELECT count(*) FROM audit_log WHERE action = 'auth.login_failed' AND user_id = 'ayse'`); n != 1 {
		t.Errorf("%d failed sign-ins in the list", n)
	}
	for range cap(e.s.jobs) { // make room again for the cleanup of the test
		<-e.s.jobs
	}
}
