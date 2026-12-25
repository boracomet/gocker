package core

import (
	"maps"
	"strings"
	"sync"
	"time"
)

// Place names what runs an app and where: "docker" or "process" on this machine, "docker@srv_x" on a server that was
// added to the panel.
func Place(driver, server string) string {
	if server == "" {
		return driver
	}
	return driver + "@" + server
}

// ServerOf is the server of a place, "" for this machine.
func ServerOf(place string) string {
	_, server, _ := strings.Cut(place, "@")
	return server
}

// Place tells what runs the app.
func (a App) Place() string { return Place(a.Driver, a.ServerID) }

// Drivers finds what runs an app by its place. Servers come and go while Gocker runs.
type Drivers struct {
	mu sync.RWMutex
	m  map[string]Driver
}

// NewDrivers starts with the drivers of this machine.
func NewDrivers(m map[string]Driver) *Drivers {
	d := &Drivers{m: map[string]Driver{}}
	maps.Copy(d.m, m)
	return d
}

// Get returns the driver of a place, or nil.
func (d *Drivers) Get(place string) Driver {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.m[place]
}

// Set adds a place.
func (d *Drivers) Set(place string, drv Driver) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.m[place] = drv
}

// Drop forgets a place.
func (d *Drivers) Drop(place string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.m, place)
}

// All returns a copy of the whole table.
func (d *Drivers) All() map[string]Driver {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return maps.Clone(d.m)
}

// MachineState is how a machine is doing, as last measured.
type MachineState struct {
	ID     string // of a server, "" = this machine
	Name   string
	System string // "Ubuntu 24.04"
	Cores  int
	Uptime time.Duration // 0 = unknown
	CPU    float64       // percent of all cores, -1 = unknown
	Load   float64       // 0 = unknown

	MemUsed, MemTotal   uint64 // a total of 0 = unknown
	DiskUsed, DiskTotal uint64
}
