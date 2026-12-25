package core

import "testing"

func TestPeople(t *testing.T) {
	ada := Member{ID: "1", Email: "ada@example.com", Domain: "example.com", Groups: []string{"devs"}}
	left := Member{ID: "2", Email: "ada@example.com"} // the address is hers, the company does not vouch for it
	for _, c := range []struct {
		who  string
		m    Member
		want bool
	}{
		{"ada@example.com", ada, true}, {"@example.com", ada, true}, {"devs", ada, true}, {AnyAccount, ada, true},
		{"bob@example.com", ada, false}, {"@ample.com", ada, false}, {"example.com", ada, false}, {"ops", ada, false}, {"", Member{ID: "3"}, false},
		{"ada@example.com", left, true}, {"@example.com", left, false}, {"@", Member{ID: "3"}, false}, {"boss@example.com", Member{ID: "3", Groups: []string{"boss@example.com"}}, false}, {AnyAccount, Member{World: true}, false},
	} {
		if got := (&People{Key: "k", Who: []string{c.who}}).Let(c.m); got != c.want {
			t.Errorf("%q and %+v: %v", c.who, c.m, got)
		}
	}
	if (&People{Who: []string{AnyAccount}}).Let(ada) || (&People{Key: "k"}).Let(ada) {
		t.Error("a list that could not be read lets somebody in")
	}
}
