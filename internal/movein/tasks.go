package movein

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

// Both panels run commands at fixed times inside a container of an app, as we do.

const longest = 24 * 60 * 60 // seconds; Dokploy ends no command by itself

// coolifyTasks asks for the commands of an app or a service. Older versions do not hand them out.
func (i *Item) coolifyTasks(ctx context.Context, c *client, at string) error {
	var list []struct {
		Name, Command, Frequency, Container, Timeout text
		Enabled                                      *text
	}
	if err := c.extra(ctx, at+"/scheduled-tasks", &list); err != nil {
		return err
	}
	for _, x := range list {
		i.addTask(core.Task{Name: x.Name.s(), Command: string(x.Command), Schedule: x.Frequency.s(), Service: x.Container.s(), Timeout: x.Timeout.n(), Enabled: x.Enabled == nil || x.Enabled.yes()})
	}
	return nil
}

func (i *Item) dokployTasks(ctx context.Context, c *client) error {
	kind := "application"
	if i.Kind == KindCompose {
		kind = "compose"
	}
	var list []struct {
		Name, Command, CronExpression, ServiceName text
		Enabled                                    *text
	}
	if err := c.extra(ctx, "/schedule.list?"+url.Values{"id": {i.ID}, "scheduleType": {kind}}.Encode(), &list); err != nil {
		return err
	}
	for _, x := range list {
		i.addTask(core.Task{Name: x.Name.s(), Command: string(x.Command), Schedule: x.CronExpression.s(), Service: x.ServiceName.s(), Timeout: longest, Enabled: x.Enabled == nil || x.Enabled.yes()})
	}
	return nil
}

func (i *Item) addTask(t core.Task) {
	if strings.TrimSpace(t.Command) == "" {
		return
	}
	t.Schedule = schedule(t.Schedule)
	if t.Service = i.part(t.Service); t.Timeout < 1 || t.Timeout > longest {
		t.Timeout = longest
	}
	i.Tasks = append(i.Tasks, t)
}

// part is the service of a project that the other panel means. "" is the one that answers the visitors.
func (i *Item) part(name string) string {
	if i.Kind != KindCompose {
		return ""
	}
	o, err := compose.Peek([]byte(i.Compose.Text))
	if err != nil || len(o.Services) == 0 {
		return name
	}
	there := func(s string) bool {
		return slices.ContainsFunc(o.Services, func(x compose.Part) bool { return x.Name == s })
	}
	if short, _, _ := strings.Cut(name, "-"+cmp.Or(i.Host, "-")); !there(name) && there(short) { // the name of the container instead
		return short
	}
	if name == "" && len(o.Services) == 1 {
		return o.Services[0].Name
	}
	return name
}

// schedule writes a time the way we read it. What it does not know stays as it is.
func schedule(line string) string {
	f := strings.Fields(strings.ReplaceAll(line, "?", "*"))
	switch {
	case len(f) == 6 && f[0] == "0": // with seconds in front
		f = f[1:]
	case len(f) != 1:
	case f[0] == "every_minute":
		return "* * * * *"
	case slices.Contains([]string{"hourly", "daily", "weekly", "monthly", "yearly"}, f[0]):
		return "@" + f[0]
	}
	return strings.Join(f, " ")
}
