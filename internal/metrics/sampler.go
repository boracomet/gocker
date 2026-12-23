package metrics

import (
	"context"
	"log/slog"
	"time"

	"github.com/boracomet/gocker/internal/events"
)

func (s *Service) runMachine(ctx context.Context) {
	defer s.shutdown(ctx)
	// Two readings a moment apart: the first CPU and network figures are then real.
	s.prev = s.src.read(ctx)
	select {
	case <-ctx.Done():
		return
	case <-time.After(s.prime):
	}
	s.sample(ctx)
	t := time.NewTimer(s.interval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
			// Sample at once when the last one is already older than the live pace.
			if s.now().Sub(s.prev.at) >= watchedEvery {
				s.sample(ctx)
			}
		case <-t.C:
			s.sample(ctx)
		}
		t.Reset(s.interval())
	}
}

// sample reads the machine once and hands the result to viewers and to the history.
func (s *Service) sample(ctx context.Context) {
	cur := s.src.read(ctx)
	if ctx.Err() != nil {
		return
	}
	r := compute(s.prev, cur)
	selfCPU := 0.0
	if dt := cur.at.Sub(s.prev.at).Seconds(); dt > 0 && cur.selfCPU >= s.prev.selfCPU && s.prev.selfOK && cur.selfOK {
		selfCPU = (cur.selfCPU - s.prev.selfCPU) / dt * 100
	}
	s.prev = cur

	s.mu.Lock()
	s.latest = r
	s.selfMem, s.selfCPU = cur.selfMem, selfCPU
	for ch := range s.watchers {
		select {
		case ch <- events.Message{Event: "sample", Data: r.Sample}:
		default: // a slow browser misses a sample
		}
	}
	// A sample without CPU or memory would draw a zero that never happened.
	ok := r.CPUOK && r.MemOK
	if ok {
		if done, full := s.fine.add(r); full {
			s.ring.push(done)
		}
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	if done, full := s.minute.add(r); full {
		s.save(ctx, "", 60, done)
	}
	if done, full := s.long.add(r); full {
		s.save(ctx, "", 900, done)
	}
}

// shutdown keeps the started minute and quarter hour, then ends every live view.
func (s *Service) shutdown(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if done, ok := s.minute.take(); ok {
		s.save(ctx, "", 60, done)
	}
	if done, ok := s.long.take(); ok {
		s.save(ctx, "", 900, done)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for ch := range s.watchers {
		delete(s.watchers, ch)
		close(ch)
	}
}

func (s *Service) save(ctx context.Context, appID string, res int, p Sample) {
	_, err := s.st.DB.ExecContext(ctx, `INSERT INTO metrics (app_id, res, at, cpu, mem, disk, net_rx, net_tx, load1, disk_read, disk_write) VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (app_id, res, at) DO UPDATE SET cpu=excluded.cpu, mem=excluded.mem, disk=excluded.disk, net_rx=excluded.net_rx, net_tx=excluded.net_tx, load1=excluded.load1, disk_read=excluded.disk_read, disk_write=excluded.disk_write`,
		appID, res, p.At, p.CPU, int64(p.MemUsed), int64(p.DiskUsed), int64(p.NetRx), int64(p.NetTx), p.Load1, int64(p.DiskRead), int64(p.DiskWrite))
	if err != nil && ctx.Err() == nil {
		slog.Warn("usage history not saved", "err", err)
	}
}

// clean removes rows that are older than their resolution is kept.
func (s *Service) clean(ctx context.Context) {
	now := s.now()
	_, err := s.st.DB.ExecContext(ctx, `DELETE FROM metrics WHERE (res = 60 AND at < ?) OR (res = 900 AND at < ?)`,
		now.Add(-24*time.Hour).UnixMilli(), now.Add(-30*24*time.Hour).UnixMilli())
	if err != nil && ctx.Err() == nil {
		slog.Warn("old usage history not removed", "err", err)
	}
}
