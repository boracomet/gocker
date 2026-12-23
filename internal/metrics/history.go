package metrics

import (
	"context"
	"time"
)

const maxPoints = 300

type span struct {
	length time.Duration
	res    int // which stored rows to read
}

var ranges = map[string]span{
	"1h":  {time.Hour, 60},
	"24h": {24 * time.Hour, 60},
	"7d":  {7 * 24 * time.Hour, 900},
	"30d": {30 * 24 * time.Hour, 900},
}

// stepFor is the distance between points: a whole number of rows that gives at most maxPoints.
func stepFor(sp span) int {
	if sp.length == time.Hour {
		return sp.res
	}
	sec := int(sp.length / time.Second)
	rows := (sec + maxPoints*sp.res - 1) / (maxPoints * sp.res)
	return rows * sp.res
}

// history returns the points of a range. Stretches without measurements simply have no points.
func (s *Service) history(ctx context.Context, appID string, sp span) (step int, points []Sample, err error) {
	from := s.now().Add(-sp.length).UnixMilli()
	step = stepFor(sp)
	var recent []Sample
	if appID == "" && sp.length == time.Hour {
		s.mu.Lock()
		recent = s.ring.since(from)
		if p, ok := s.fine.peek(); ok {
			recent = append(recent, p)
		}
		s.mu.Unlock()
		if len(recent) > 0 && recent[0].At <= from+70_000 {
			return int(idleEvery / time.Second), recent, nil
		}
	}
	points, err = s.rows(ctx, appID, sp.res, step, from)
	if err != nil {
		return 0, nil, err
	}
	// Right after a restart the ring is short: older minutes come from the database,
	// and the ring only adds the minutes that are not stored yet.
	last := int64(0)
	if len(points) > 0 {
		last = points[len(points)-1].At
	}
	b := bucket{width: int64(step) * 1000}
	for _, p := range recent {
		if p.At-p.At%b.width <= last {
			continue
		}
		if done, full := b.add(Reading{Sample: p, DiskOK: p.DiskUsed > 0, NetOK: true, LoadOK: true, IOOK: true}); full {
			points = append(points, done)
		}
	}
	if done, ok := b.take(); ok {
		points = append(points, done)
	}
	return step, points, nil
}

func (s *Service) rows(ctx context.Context, appID string, res, step int, from int64) ([]Sample, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT (at / ?1) * ?1 AS t, AVG(cpu), CAST(AVG(mem) AS INTEGER), CAST(COALESCE(AVG(NULLIF(disk,0)),0) AS INTEGER),
		CAST(AVG(net_rx) AS INTEGER), CAST(AVG(net_tx) AS INTEGER), AVG(load1), CAST(AVG(disk_read) AS INTEGER), CAST(AVG(disk_write) AS INTEGER)
		FROM metrics WHERE app_id = ?2 AND res = ?3 AND at >= ?4 GROUP BY t ORDER BY t`, int64(step)*1000, appID, res, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Sample{}
	for rows.Next() {
		var p Sample
		if err := rows.Scan(&p.At, &p.CPU, &p.MemUsed, &p.DiskUsed, &p.NetRx, &p.NetTx, &p.Load1, &p.DiskRead, &p.DiskWrite); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
