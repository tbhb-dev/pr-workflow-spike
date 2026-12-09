// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package lease is Q's per-host lease table and usage-aware admission gate. One table per host
// state folder, shared by every process of that host under a file lock. A lease is provisional at
// ClaimHost, confirmed at OpenWorkspace, and freed at CloseWorkspace.
package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"go.temporal.io/sdk/worker"
)

const (
	Provisional = "provisional"
	Confirmed   = "confirmed"
	Quarantined = "quarantined"
)

// Lease is one entry of the table, keyed by run key.
type Lease struct {
	RunKey string    `json:"run_key"`
	State  string    `json:"state"`
	Branch string    `json:"branch,omitempty"`
	Taken  time.Time `json:"taken"`
	// Pid is the detached step process holding the lease, if it is a command step.
	Pid int `json:"pid,omitempty"`
}

type file struct {
	Leases    map[string]Lease `json:"leases"`
	LastGrant time.Time        `json:"last_grant"`
}

// Denial is why the gate refused. The reasons are L's grant-denied reasons that the spike has an input for.
type Denial struct{ Reason string }

func (d *Denial) Error() string { return "host_busy: " + d.Reason }

// Pressure is the latest reading. Load is the 1-minute load per core.
type Pressure struct {
	Load float64
	At   time.Time
	Src  string // "override" when the spike's override file set it
}

// Table is the host's lease table plus the gate's inputs.
type Table struct {
	Dir         string
	MaxRuns     int
	PressureMax float64
	Ramp        time.Duration
	Provisional time.Duration
	Now         func() time.Time
	ReadLoad    func() (float64, error)
}

// New makes a table under dir.
func New(dir string, maxRuns int, pressureMax float64, ramp, provisional time.Duration) *Table {
	return &Table{Dir: dir, MaxRuns: maxRuns, PressureMax: pressureMax, Ramp: ramp, Provisional: provisional,
		Now: time.Now, ReadLoad: systemLoadPerCore}
}

func (t *Table) path() string { return filepath.Join(t.Dir, "leases.json") }

// lock takes the file lock, loads the table, runs f, and writes it back.
func (t *Table) with(f func(*file) error) error {
	if err := os.MkdirAll(t.Dir, 0o755); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(t.Dir, "leases.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) //nolint:errcheck
	d := &file{Leases: map[string]Lease{}}
	if b, err := os.ReadFile(t.path()); err == nil {
		_ = json.Unmarshal(b, d)
		if d.Leases == nil {
			d.Leases = map[string]Lease{}
		}
	}
	// a provisional lease that nothing confirmed frees itself
	for k, l := range d.Leases {
		if l.State == Provisional && t.Now().Sub(l.Taken) > t.Provisional {
			delete(d.Leases, k)
		}
	}
	if err := f(d); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(d, "", " ")
	tmp := t.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, t.path())
}

// Reading returns the pressure reading. The file <dir>/pressure-override, holding a number, replaces
// the system reading: the spike's scripted way to raise pressure (test 4).
func (t *Table) Reading() Pressure {
	if b, err := os.ReadFile(filepath.Join(t.Dir, "pressure-override")); err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil {
			return Pressure{Load: v, At: t.Now(), Src: "override"}
		}
	}
	v, err := t.ReadLoad()
	if err != nil {
		return Pressure{Load: 0, At: t.Now(), Src: "unreadable"}
	}
	return Pressure{Load: v, At: t.Now(), Src: "system"}
}

func (t *Table) check(d *file) *Denial {
	if len(d.Leases) >= t.MaxRuns {
		return &Denial{"leases_full"}
	}
	if p := t.Reading(); p.Load > t.PressureMax {
		return &Denial{fmt.Sprintf("pressure(load %.2f > %.2f, %s)", p.Load, t.PressureMax, p.Src)}
	}
	if t.Ramp > 0 && t.Now().Sub(d.LastGrant) < t.Ramp {
		return &Denial{"ramp"}
	}
	return nil
}

// Admitting reports whether a claim would be granted now, without taking a lease.
func (t *Table) Admitting() (bool, string) {
	var den *Denial
	_ = t.with(func(d *file) error { den = t.check(d); return nil })
	if den != nil {
		return false, den.Reason
	}
	return true, ""
}

// Claim takes a provisional lease for runKey, or returns the one it already holds (a retried activity).
// A denial is *Denial. The gate is tested again here, under the lock, as Q says.
func (t *Table) Claim(runKey, branch string) (Lease, error) {
	var out Lease
	err := t.with(func(d *file) error {
		if l, ok := d.Leases[runKey]; ok {
			out = l
			return nil
		}
		if den := t.check(d); den != nil {
			return den
		}
		out = Lease{RunKey: runKey, State: Provisional, Branch: branch, Taken: t.Now()}
		d.Leases[runKey] = out
		d.LastGrant = t.Now()
		return nil
	})
	return out, err
}

var ErrLeaseExpired = errors.New("lease_expired")

// Confirm marks the lease confirmed; a missing lease is lease_expired (non-retryable in the activity).
func (t *Table) Confirm(runKey string) error {
	return t.with(func(d *file) error {
		l, ok := d.Leases[runKey]
		if !ok {
			return ErrLeaseExpired
		}
		l.State = Confirmed
		d.Leases[runKey] = l
		return nil
	})
}

// Free removes the lease. Quarantine keeps it, marked, when the wrapper hasn't confirmed exit.
func (t *Table) Free(runKey string, quarantine bool) error {
	return t.with(func(d *file) error {
		if quarantine {
			if l, ok := d.Leases[runKey]; ok {
				l.State = Quarantined
				d.Leases[runKey] = l
			}
			return nil
		}
		delete(d.Leases, runKey)
		return nil
	})
}

// Count is the number of leases held.
func (t *Table) Count() int {
	n := 0
	_ = t.with(func(d *file) error { n = len(d.Leases); return nil })
	return n
}

// systemLoadPerCore reads the 1-minute load average divided by the core count.
func systemLoadPerCore() (float64, error) {
	cores := float64(runtime.NumCPU())
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		f := strings.Fields(string(b))
		if len(f) > 0 {
			v, err := strconv.ParseFloat(f[0], 64)
			return v / cores, err
		}
	}
	out, err := execOutput("sysctl", "-n", "vm.loadavg") // "{ 1.23 2.34 3.45 }"
	if err != nil {
		return 0, err
	}
	f := strings.Fields(strings.Trim(out, "{} \n"))
	if len(f) == 0 {
		return 0, errors.New("no load")
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return v / cores, err
}

// Gate is the claim queues' slot supplier: it grants a slot only while the table would grant a lease.
// ReserveSlot blocks until it would, so a refusing host stops polling the claim queue and the task waits
// where another host can take it. The activity tests again under the lock (Claim).
type Gate struct {
	T      *Table
	Poll   time.Duration
	issued atomic.Int64
	Denied atomic.Int64 // counts refusals by the gate before a poll
}

func (g *Gate) ReserveSlot(ctx context.Context, _ worker.SlotReservationInfo) (*worker.SlotPermit, error) {
	for {
		if ok, _ := g.T.Admitting(); ok {
			g.issued.Add(1)
			return &worker.SlotPermit{}, nil
		}
		g.Denied.Add(1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(g.Poll):
		}
	}
}

func (g *Gate) TryReserveSlot(worker.SlotReservationInfo) *worker.SlotPermit {
	if ok, _ := g.T.Admitting(); ok {
		g.issued.Add(1)
		return &worker.SlotPermit{}
	}
	g.Denied.Add(1)
	return nil
}
func (g *Gate) MarkSlotUsed(worker.SlotMarkUsedInfo) {}
func (g *Gate) ReleaseSlot(worker.SlotReleaseInfo)   { g.issued.Add(-1) }
func (g *Gate) MaxSlots() int                        { return 0 } // unbounded as a count: the table is the bound

// SetPid records the process that holds a lease, so a restarted service can tell a live step from a dead one.
func (t *Table) SetPid(runKey string, pid int) error {
	return t.with(func(d *file) error {
		if l, ok := d.Leases[runKey]; ok {
			l.Pid = pid
			d.Leases[runKey] = l
		}
		return nil
	})
}

// Reap frees leases that nothing holds any more: a command step whose process is gone, or any confirmed
// lease older than maxAge (K's quarantine, in miniature). It returns the keys it freed.
func (t *Table) Reap(maxAge time.Duration, alive func(pid int) bool) []string {
	var freed []string
	_ = t.with(func(d *file) error {
		for k, l := range d.Leases {
			dead := l.State == Confirmed && l.Pid > 0 && !alive(l.Pid)
			old := l.State != Provisional && t.Now().Sub(l.Taken) > maxAge
			if dead || old {
				delete(d.Leases, k)
				freed = append(freed, k)
			}
		}
		return nil
	})
	return freed
}

// Keys lists the leases held, with their state and age, so a liveness check can ask Temporal about each.
func (t *Table) Keys() []Lease {
	var out []Lease
	_ = t.with(func(d *file) error {
		for _, l := range d.Leases {
			out = append(out, l)
		}
		return nil
	})
	return out
}
