package store

import (
	"context"
	"testing"
)

func TestKeepSettingWaitsForTheDisk(t *testing.T) {
	s, ctx := open(t), context.Background()
	if err := s.KeepSetting(ctx, "a", []int{1}); err != nil {
		t.Fatal(err)
	}
	if err := s.KeepSetting(ctx, "a", []int{2}); err != nil {
		t.Fatal(err)
	}
	var got []int
	if ok, err := s.Setting(ctx, "a", &got); err != nil || !ok || len(got) != 1 || got[0] != 2 {
		t.Fatalf("%v, %v, %v", got, ok, err)
	}
	if s.Postgres() {
		return
	}
	if err := s.Durably(ctx, `INSERT INTO settings (key, value) SELECT 'level', synchronous FROM pragma_synchronous`); err != nil {
		t.Fatal(err)
	}
	level := func(query string) (n int) {
		if err := s.DB.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := level(`SELECT value FROM settings WHERE key = 'level'`); n != 2 {
		t.Errorf("it does not wait for the disk: %d", n)
	}
	if n := level(`PRAGMA synchronous`); n != 1 {
		t.Errorf("the connection stays slow: %d", n)
	}
}
