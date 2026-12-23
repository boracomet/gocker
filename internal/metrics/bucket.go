package metrics

// bucket averages the samples of one stretch of time. Values that were not measured do not count.
type bucket struct {
	width, start           int64
	n, nDisk, nNet, nLoad  int
	cpu, mem, disk, rx, tx float64
	load                   float64
	nIO                    int
	read, write            float64
}

// add puts r in its bucket. When r belongs to a later one, the finished average comes back.
func (b *bucket) add(r Reading) (done Sample, full bool) {
	start := r.At - r.At%b.width
	if b.n > 0 && start != b.start {
		done, full = b.take()
	}
	b.start = start
	b.n++
	b.cpu += r.CPU
	b.mem += float64(r.MemUsed)
	if r.DiskOK {
		b.nDisk++
		b.disk += float64(r.DiskUsed)
	}
	if r.NetOK {
		b.nNet++
		b.rx += float64(r.NetRx)
		b.tx += float64(r.NetTx)
	}
	if r.IOOK {
		b.nIO++
		b.read += float64(r.DiskRead)
		b.write += float64(r.DiskWrite)
	}
	if r.LoadOK {
		b.nLoad++
		b.load += r.Load1
	}
	return done, full
}

// peek is the average so far.
func (b *bucket) peek() (Sample, bool) {
	if b.n == 0 {
		return Sample{}, false
	}
	avg := func(sum float64, n int) float64 {
		if n == 0 {
			return 0
		}
		return sum / float64(n)
	}
	return Sample{
		At: b.start, CPU: avg(b.cpu, b.n), MemUsed: uint64(avg(b.mem, b.n)), DiskUsed: uint64(avg(b.disk, b.nDisk)),
		NetRx: uint64(avg(b.rx, b.nNet)), NetTx: uint64(avg(b.tx, b.nNet)), Load1: avg(b.load, b.nLoad),
		DiskRead: uint64(avg(b.read, b.nIO)), DiskWrite: uint64(avg(b.write, b.nIO)),
	}, true
}

// take returns the average and empties the bucket.
func (b *bucket) take() (Sample, bool) {
	p, ok := b.peek()
	*b = bucket{width: b.width}
	return p, ok
}

// ring holds the newest size samples in order.
type ring struct {
	size, next int
	buf        []Sample
}

func (r *ring) push(p Sample) {
	if len(r.buf) < r.size {
		r.buf = append(r.buf, p)
		return
	}
	r.buf[r.next] = p
	r.next = (r.next + 1) % r.size
}

// since returns the samples from at onwards, oldest first.
func (r *ring) since(at int64) []Sample {
	out := []Sample{}
	for i := range r.buf {
		if p := r.buf[(r.next+i)%len(r.buf)]; p.At >= at {
			out = append(out, p)
		}
	}
	return out
}
