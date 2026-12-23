package runtime

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// statsEntry remembers the last reading of a container: its processor use is the difference between two.
type statsEntry struct {
	seen    time.Time // by this machine's clock; the engine may live in a virtual machine with another one
	at      time.Time // by the engine's clock
	cpu     uint64    // nanoseconds since the start
	percent float64
	limit   uint64
}

const (
	minSample = 200 * time.Millisecond // closer readings give noise
	maxSample = 5 * time.Minute        // an average over longer is not "now"
)

type statsReply struct {
	Read     time.Time `json:"read"`
	CPUStats struct {
		CPUUsage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		Rx uint64 `json:"rx_bytes"`
		Tx uint64 `json:"tx_bytes"`
	} `json:"networks"`
	BlkioStats struct {
		Bytes []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

// Stats takes one reading. The first one for a container needs two, half a second apart.
func (d *Docker) Stats(ctx context.Context, id string) (core.InstanceStats, error) {
	d.statsMu.Lock()
	last, known := d.stats[id]
	d.statsMu.Unlock()
	var e *engine
	var err error
	if known { // its labels were checked when it was first read
		e, _, err = d.connect(ctx)
	} else {
		var c container
		if e, c, err = d.owned(ctx, id); err == nil {
			last.limit = c.HostConfig.Memory
		}
	}
	if err != nil {
		return core.InstanceStats{}, err
	}
	if !known || time.Since(last.seen) > maxSample {
		s, err := d.readStats(ctx, e, id)
		if err != nil {
			return core.InstanceStats{}, err
		}
		last.at, last.cpu, last.percent = s.Read, s.CPUStats.CPUUsage.Total, 0
		select {
		case <-ctx.Done():
			return core.InstanceStats{}, ctx.Err()
		case <-time.After(d.sampleGap):
		}
	}
	s, err := d.readStats(ctx, e, id)
	if err != nil {
		return core.InstanceStats{}, err
	}
	now := last
	if gap := s.Read.Sub(last.at); gap >= min(minSample, d.sampleGap) || gap < 0 {
		now.seen, now.at, now.cpu = time.Now(), s.Read, s.CPUStats.CPUUsage.Total
		now.percent = cpuPercent(last.cpu, s.CPUStats.CPUUsage.Total, gap)
	}
	d.statsMu.Lock()
	d.stats[id] = now
	d.statsMu.Unlock()

	out := core.InstanceStats{CPUPercent: now.percent, MemoryBytes: s.memory(), MemoryLimit: now.limit}
	for _, n := range s.Networks {
		out.NetRxBytes += n.Rx
		out.NetTxBytes += n.Tx
	}
	for _, b := range s.BlkioStats.Bytes { // one line for each disk
		switch strings.ToLower(b.Op) { // "Read" with cgroup v1, "read" with v2
		case "read":
			out.DiskReadBytes += b.Value
		case "write":
			out.DiskWriteBytes += b.Value
		}
	}
	return out, nil
}

func (d *Docker) readStats(ctx context.Context, e *engine, id string) (statsReply, error) {
	var s statsReply
	err := e.call(ctx, http.MethodGet, "/containers/"+id+"/stats", url.Values{"stream": {"false"}, "one-shot": {"true"}}, nil, &s)
	if hasStatus(err, http.StatusNotFound) {
		d.dropStats(id)
		return s, core.ErrNotFound
	}
	return s, d.engineError(err)
}

// cpuPercent is 100 for one busy core. A counter that went back means the container was restarted.
func cpuPercent(before, after uint64, gap time.Duration) float64 {
	if gap <= 0 || after < before {
		return 0
	}
	return float64(after-before) / float64(gap.Nanoseconds()) * 100
}

// memory leaves out files the kernel keeps in memory only as long as nobody needs the space.
func (s statsReply) memory() uint64 {
	m := s.MemoryStats
	cache, ok := m.Stats["inactive_file"] // cgroup v2
	if v1, old := m.Stats["total_inactive_file"]; old {
		cache, ok = v1, true
	}
	if !ok || cache > m.Usage {
		return m.Usage
	}
	return m.Usage - cache
}

func (d *Docker) dropStats(id string) {
	d.statsMu.Lock()
	delete(d.stats, id)
	d.statsMu.Unlock()
}

// keepStats forgets containers that no longer exist.
func (d *Docker) keepStats(in []core.Instance) {
	d.statsMu.Lock()
	defer d.statsMu.Unlock()
	alive := make(map[string]bool, len(in))
	for _, i := range in {
		alive[i.ID] = true
	}
	for id := range d.stats {
		if !alive[id] {
			delete(d.stats, id)
		}
	}
}
