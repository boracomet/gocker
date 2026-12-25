package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/movein"
)

// coolifyTown is an engine on which a Coolify runs whose API its owner had switched off.
type coolifyTown struct {
	*oldTown
	port   int
	gone   bool
	deaf   int  // so many commands get no answer
	lost   bool // the command that makes the key never arrives
	on     bool
	keys   []string
	looked int
}

func (o *coolifyTown) Neighbors(context.Context) ([]core.Neighbor, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.looked++; o.gone {
		return nil, nil
	}
	return []core.Neighbor{{ID: "c-panel", Name: "coolify", Image: "coolify:4.0.1", Running: true, Ports: []core.NeighborPort{{HostIP: "127.0.0.1", HostPort: o.port, Port: 8080, Protocol: "tcp"}}}}, nil
}

func (o *coolifyTown) AskNeighbor(ctx context.Context, _ string, _ io.Reader, cmd ...string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.deaf > 0 {
		o.deaf--
		return "", errors.New("no answer")
	}
	php := cmd[len(cmd)-1]
	switch {
	case strings.Contains(php, "findOrFail"):
		if o.lost {
			return "", errors.New("the engine went away")
		}
		o.keys, o.on = append(o.keys, "ours"), true
		return `GOCKER<{"id":"12"}>`, nil
	case strings.Contains(php, "delete()"):
		n := len(o.keys)
		if o.keys = nil; n > 0 || strings.Contains(php, "|| true)") {
			o.on = o.on && !strings.Contains(php, `"is_api_enabled" => false`)
		}
		return fmt.Sprintf(`GOCKER<{"gone":%d}>`, n), nil
	}
	return fmt.Sprintf(`GOCKER<{"user":"0","team":"0","on":%t,"only":""}>`, o.on), nil
}

// clean tells whether the old panel is as its owner left it.
func (o *coolifyTown) clean() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.on && len(o.keys) == 0
}

func newCoolifyTown(t *testing.T, during http.HandlerFunc) (*conversion, *coolifyTown) {
	c := newConversion(t)
	c.taken.state = nil
	web := httptest.NewServer(during)
	t.Cleanup(web.Close)
	u, err := url.Parse(web.URL)
	c.must(err)
	port, err := strconv.Atoi(u.Port())
	c.must(err)
	town := &coolifyTown{oldTown: c.town, port: port}
	c.o.Drivers = core.NewDrivers(map[string]core.Driver{core.DriverDocker: town})
	return c, town
}

func (c *conversion) written() map[string]movein.Trace {
	all, err := c.keysThere(context.Background())
	c.must(err)
	return all
}

// restart is the next start of Gocker on the same data.
func (c *conversion) restart() *Service {
	again := c.open(c.st, c.o.DataDir)
	again.o.Drivers, again.o.Proxy = c.o.Drivers, c.o.Proxy
	again.resumeTakeover(context.Background())
	return again
}

// killed makes a key and then nothing more, as if the power had gone.
func (c *conversion) killed(town *coolifyTown) {
	c.t.Helper()
	found, err := movein.Find(context.Background(), town)
	c.must(err)
	_, _ = movein.MakeKey(context.Background(), town, found[0], func(t movein.Trace) error { return c.noteKey(context.Background(), movein.Coolify, t) })
	if len(c.written()) != 1 {
		c.t.Fatal("what has to be taken back is not written down")
	}
}

func TestTheOldPanelIsLeftAsItWas(t *testing.T) {
	var c *conversion
	var town *coolifyTown
	asked := 0
	c, town = newCoolifyTown(t, func(w http.ResponseWriter, r *http.Request) {
		asked++
		_, secret, _ := strings.Cut(r.Header.Get("Authorization"), "|")
		var raw any
		there, _ := c.st.Setting(context.Background(), settingTakeKeys, &raw)
		if text := fmt.Sprint(raw); !there || !strings.Contains(text, "coolify") || secret == "" || strings.Contains(text, secret) {
			t.Errorf("written down while the key is used: %v", there)
		}
		if town.clean() {
			t.Error("the API is not open")
		}
		if c.taken.keyMu.TryLock() {
			t.Error("somebody could take the key back while it is used")
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, err := c.readOld(context.Background(), takeBody{Panel: movein.Coolify}); err == nil || asked == 0 {
		t.Fatalf("the panel was asked %d times: %v", asked, err)
	}
	if !town.clean() || len(c.written()) != 0 || c.taken.tidy.Load() {
		t.Errorf("something is left: %+v", c.written())
	}
}

func TestSomebodyClosesThePageWhileTheOldPanelIsRead(t *testing.T) {
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	c, town := newCoolifyTown(t, func(http.ResponseWriter, *http.Request) { leave() })
	if _, err := c.readOld(ctx, takeBody{Panel: movein.Coolify}); err == nil || ctx.Err() == nil {
		t.Fatalf("it was read to the end: %v", err)
	}
	if !town.clean() || len(c.written()) != 0 || c.taken.tidy.Load() {
		t.Errorf("something is left: %+v", c.written())
	}
}

func TestAKeyIsTakenBackAfterARestart(t *testing.T) {
	c, town := newCoolifyTown(t, http.NotFound)
	c.killed(town)
	if town.clean() {
		t.Fatal("the API should be open now")
	}
	town.deaf = 3 // after a power cut the old panel needs a while, too
	again := c.restart()
	c.until("the switch to be off again", func() bool { return town.clean() && len(c.written()) == 0 })
	c.until("the work to end", func() bool { return !again.taken.tidy.Load() })
}

func TestNothingRunsWithoutAKeyToTakeBack(t *testing.T) {
	c, town := newCoolifyTown(t, http.NotFound)
	if again := c.restart(); again.taken.tidy.Load() || town.looked > 0 {
		t.Error("it looks for something that is not there")
	}
}

func TestAnOldPanelThatIsGoneNeedsNothing(t *testing.T) {
	c, town := newCoolifyTown(t, http.NotFound)
	c.killed(town)
	town.gone = true
	c.restart()
	c.until("the note to go", func() bool { return len(c.written()) == 0 })
}

func TestAnEarlierKeyIsTakenBackBeforeTheNextReading(t *testing.T) {
	c, town := newCoolifyTown(t, http.NotFound)
	c.killed(town)
	_, _ = c.readOld(context.Background(), takeBody{Panel: movein.Coolify})
	if !town.clean() || len(c.written()) != 0 {
		t.Errorf("the switch was taken for one of the owner: %+v", c.written())
	}
	c.killed(town)
	_, _ = c.readOld(context.Background(), takeBody{Panel: movein.Coolify, Key: "1|own"})
	if !town.clean() {
		t.Error("with a key of the person it stays open")
	}
}

func TestAKeyThatCannotBeTakenBackIsTriedAgain(t *testing.T) {
	var c *conversion
	var town *coolifyTown
	c, town = newCoolifyTown(t, func(w http.ResponseWriter, _ *http.Request) {
		town.mu.Lock()
		defer town.mu.Unlock()
		town.deaf = 2
		w.WriteHeader(http.StatusInternalServerError)
	})
	_, _ = c.readOld(context.Background(), takeBody{Panel: movein.Coolify})
	c.until("the next try", func() bool { return town.clean() && len(c.written()) == 0 })
}

// The command may still be on its way to the old panel, and nobody knows whether it gets there.
func TestAKeyThatMayStillComeIsNotForgotten(t *testing.T) {
	c, town := newCoolifyTown(t, http.NotFound)
	c.tm.tidy = time.Hour
	town.lost = true
	c.killed(town)
	town.on = true // by its owner
	ctx := context.Background()
	if done, err := c.takeBackKey(ctx, town, movein.Coolify); err != nil || done || !town.on || len(c.written()) != 1 {
		t.Errorf("done %v, on %v, %v", done, town.on, err)
	}
	if _, err := c.readOld(ctx, takeBody{Panel: movein.Coolify}); !errors.Is(err, errTakeKey) {
		t.Errorf("a second key would hide the first: %v", err)
	}
	old := c.written()[movein.Coolify]
	old.At -= 600
	c.must(c.noteKey(ctx, movein.Coolify, old))
	if done, err := c.takeBackKey(ctx, town, movein.Coolify); err != nil || !done || !town.on || len(c.written()) != 0 {
		t.Errorf("the switch of the owner: done %v, on %v, %v", done, town.on, err)
	}
}

// A power cut right after the key was made takes away whatever is not on the disk yet.
func TestWhatHasToBeTakenBackIsOnTheDisk(t *testing.T) {
	c, town := newCoolifyTown(t, http.NotFound)
	if c.st.Postgres() {
		t.Skip("it always waits for the disk")
	}
	for _, q := range []string{`CREATE TABLE seen (level INTEGER)`,
		`CREATE TRIGGER look AFTER INSERT ON settings WHEN NEW.key = 'panel.takeover.keys' BEGIN INSERT INTO seen SELECT synchronous FROM pragma_synchronous; END`} {
		_, err := c.st.DB.Exec(q)
		c.must(err)
	}
	c.killed(town)
	level := 0
	c.must(c.st.DB.QueryRow(`SELECT level FROM seen LIMIT 1`).Scan(&level))
	if level != 2 {
		t.Errorf("Gocker goes on before the disk has it: %d", level)
	}
}

// Reading the old panel can take minutes. Neither the start of Gocker nor its end waits for that.
func TestTakingBackDoesNotWaitForAReading(t *testing.T) {
	c, town := newCoolifyTown(t, http.NotFound)
	c.killed(town)
	c.taken.keyMu.Lock()
	ended := make(chan bool)
	go func() {
		c.resumeTakeover(context.Background())
		left := !c.tidyOnce()
		c.shutdown()
		c.wg.Wait()
		ended <- left
	}()
	select {
	case left := <-ended:
		c.taken.keyMu.Unlock()
		if !left || town.clean() {
			t.Error("the key was taken away from a reading")
		}
	case <-time.After(5 * time.Second):
		c.taken.keyMu.Unlock()
		<-ended
		t.Error("it waits for the reading")
	}
}
