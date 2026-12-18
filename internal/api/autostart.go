package api

import (
	"context"
	"time"
)

const (
	// DefaultAutostartBatchSize is the number of desired-running workloads
	// started per autostart batch.
	DefaultAutostartBatchSize = 5
	// DefaultAutostartBatchDelay is the pause between autostart batches.
	DefaultAutostartBatchDelay = 30 * time.Second
)

// autostartPacer bounds autostart bursts: it allows batchSize starts, then
// waits delay before opening the next batch. One pacer is shared by VM and
// LightVM autostart so the budget applies to both workload kinds together.
type autostartPacer struct {
	batchSize int
	delay     time.Duration
	started   int
}

// newAutostartPacer creates a pacer, falling back to the default batch size
// for non-positive sizes and treating negative delays as no delay.
func newAutostartPacer(batchSize int, delay time.Duration) *autostartPacer {
	if batchSize < 1 {
		batchSize = DefaultAutostartBatchSize
	}
	if delay < 0 {
		delay = 0
	}
	return &autostartPacer{batchSize: batchSize, delay: delay}
}

// wait reserves one start in the current batch. When the batch is full it
// waits for the configured delay before starting the next batch. It returns
// false when ctx is canceled before a slot is available.
func (p *autostartPacer) wait(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if p == nil {
		return true
	}
	if p.started >= p.batchSize {
		if p.delay > 0 {
			timer := time.NewTimer(p.delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false
			case <-timer.C:
			}
		}
		p.started = 0
	}
	if ctx.Err() != nil {
		return false
	}
	p.started++
	return true
}

// ConfigureAutostartBudget sets how many desired-running workloads autostart
// launches per batch and how long it waits before launching the next batch.
// Non-positive batch sizes fall back to the default and negative delays are
// treated as zero.
func (s *Server) ConfigureAutostartBudget(batchSize int, batchDelay time.Duration) {
	s.autostartConfigured = true
	s.autostartBatchSize = batchSize
	s.autostartBatchDelay = batchDelay
}

// autostartBudget returns the configured autostart batch size and delay,
// applying the defaults when no budget was configured.
func (s *Server) autostartBudget() (int, time.Duration) {
	if !s.autostartConfigured {
		return DefaultAutostartBatchSize, DefaultAutostartBatchDelay
	}
	batchSize := s.autostartBatchSize
	if batchSize < 1 {
		batchSize = DefaultAutostartBatchSize
	}
	delay := s.autostartBatchDelay
	if delay < 0 {
		delay = 0
	}
	return batchSize, delay
}

// triggerAutostart starts an asynchronous autostart pass, or marks another
// pass pending when one is already running. Runs are single-flight so
// concurrent VPP reconnects cannot overlap autostart waves.
func (s *Server) triggerAutostart(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s.autostartStateMu.Lock()
	if s.autostartRunning {
		s.autostartPending = true
		s.autostartStateMu.Unlock()
		return
	}
	s.autostartRunning = true
	s.autostartPending = false
	s.autostartStateMu.Unlock()
	go s.runAutostart(ctx)
}

// runAutostart runs autostart passes until no pending pass remains or ctx is
// canceled. The pacer is shared across VM and LightVM autostart in each pass.
func (s *Server) runAutostart(ctx context.Context) {
	for {
		if ctx.Err() == nil {
			batchSize, delay := s.autostartBudget()
			pacer := newAutostartPacer(batchSize, delay)
			s.autostartVMs(ctx, pacer)
			s.autostartLightVMsWithPacer(ctx, pacer)
		}
		s.autostartStateMu.Lock()
		if s.autostartPending && ctx.Err() == nil {
			s.autostartPending = false
			s.autostartStateMu.Unlock()
			continue
		}
		s.autostartRunning = false
		s.autostartPending = false
		s.autostartStateMu.Unlock()
		return
	}
}
