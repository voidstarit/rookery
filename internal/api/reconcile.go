package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/voidstarit/rookery/internal/lightvm"
	"github.com/voidstarit/rookery/internal/qemu"
	"github.com/voidstarit/rookery/internal/store"
)

const vppWatchInterval = 5 * time.Second

// RunInfrastructureReconciler waits for VPP, restores all VPP-backed
// resources, then watches the VPP API for restarts and repeats reconciliation.
func (s *Server) RunInfrastructureReconciler(ctx context.Context) {
	if s.readiness == nil || s.vnfs == nil || s.networks == nil {
		return
	}
	s.lightVMStartCtx = ctx

	if err := s.reconcileVMStatuses(ctx); err != nil {
		s.logger.Warn().Err(err).Msg("VM status reconciliation failed")
	}
	if err := s.reconcileLightVMStatuses(ctx); err != nil {
		s.logger.Warn().Err(err).Msg("LightVM status reconciliation failed")
	}

	wait := time.NewTicker(2 * time.Second)
	defer wait.Stop()
	for !s.readiness.Status().VPP.Ready {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
	}

	// Rookery and VPP startup scripts run once the FD.io VPP API is reachable.
	// They run independently of the infrastructure reconciliation worker, which
	// can take longer or retry. The VPP script also runs on every reconnect.
	go s.runRookeryStartupScriptOnce()
	go s.runVPPStartupScript()
	// DHCP leases for interfaces that no longer exist are reconciled in the
	// background. The first pass runs after one interval so VMs have time to
	// reconnect and renew after a restart.
	go s.runLeaseCleanup(ctx)

	// The initial reconciliation runs in the same background worker as later
	// VPP-restart rebuilds so the watcher can detect another VPP restart while
	// the initial pass is still in progress.
	s.watchVPP(ctx, true)
}

// reconcileInfrastructure rebuilds every VPP-backed resource in dependency
// order, joining the error from each stage so one failure does not skip the
// rest. The watcher triggers autostart separately after a successful pass so
// paced workload starts cannot block VPP rebuilds.
func (s *Server) reconcileInfrastructure(ctx context.Context) error {
	var vppErrs []error
	var otherErrs []error
	if err := s.ReconcileNetworks(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileNetworkPipes(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileNetworkHostTaps(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileVhostUsers(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileRouteTables(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileACLs(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileHostInterfaces(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileVPPInterfaceAddresses(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileVPPInterfaceRouteTables(ctx); err != nil {
		vppErrs = append(vppErrs, err)
	}
	if err := s.ReconcileNAT44s(ctx); err != nil {
		otherErrs = append(otherErrs, err)
	}
	if err := s.ReconcileVNFs(ctx); err != nil {
		otherErrs = append(otherErrs, err)
	}
	if err := s.reconcileVNFBindings(ctx); err != nil {
		otherErrs = append(otherErrs, err)
	}
	if err := errors.Join(vppErrs...); err != nil {
		s.fleetReady.Store(false)
		s.fleetEpoch.Store(0)
		return errors.Join(err, errors.Join(otherErrs...))
	}
	s.fleetReady.Store(true)
	s.fleetEpoch.Add(1)
	return errors.Join(otherErrs...)
}

// startVM starts one VM, preparing remote disk attachments through the
// configured start planner when available and otherwise starting directly.
func (s *Server) startVM(ctx context.Context, vm store.VM) error {
	if s.startPlanner != nil {
		plan, err := s.startPlanner.Plan(ctx, vm)
		if err != nil {
			return err
		}
		if starter, ok := s.vms.(qemu.PreparedStarter); ok {
			return starter.StartWithPlan(ctx, vm, plan)
		}
		if len(plan.Attachments) > 0 {
			return errors.New("VM runtime does not support prepared remote starts")
		}
	}
	return s.vms.Start(ctx, vm)
}

// autostartVMs starts every VM whose desired state is running, repairs stored
// statuses for live VMs, and marks failed starts as error. Starts consume the
// shared autostart pacer and hold the run mutex only for the individual VM
// operation so pacing pauses do not block lifecycle requests. VMs without a
// disk are skipped.
func (s *Server) autostartVMs(ctx context.Context, pacer *autostartPacer) {
	if s.vms == nil {
		return
	}
	vms, err := s.store.ListVMs(ctx)
	if err != nil {
		s.logger.Warn().Err(err).Msg("could not list VMs for auto-start")
		return
	}
	for _, vm := range vms {
		if ctx.Err() != nil {
			return
		}
		if vm.DesiredState != store.DesiredRunning {
			continue
		}
		if s.vms.Running(vm.ID) {
			s.runMu.Lock()
			s.autostartVM(ctx, vm.ID)
			s.runMu.Unlock()
			continue
		}
		if len(vm.Disks) == 0 && vm.Disk == nil {
			s.logger.Warn().Str("vm_id", vm.ID).Str("vm", vm.Name).Msg("cannot auto-start VM without a disk")
			continue
		}
		if !pacer.wait(ctx) {
			return
		}
		s.runMu.Lock()
		s.autostartVM(ctx, vm.ID)
		s.runMu.Unlock()
	}
}

// autostartVM reloads and starts one desired-running VM while runMu is held,
// repairing an already-running VM's status and recording start failures.
func (s *Server) autostartVM(ctx context.Context, id string) {
	current, err := s.store.GetVM(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		s.logger.Warn().Err(err).Str("vm_id", id).Msg("could not reload VM for auto-start")
		return
	}
	if current.DesiredState != store.DesiredRunning {
		return
	}
	if s.vms.Running(current.ID) {
		if current.Status != store.StatusRunning {
			if _, err := s.store.SetVMStatus(ctx, current.ID, store.StatusRunning); err != nil {
				s.logger.Warn().Err(err).Str("vm_id", current.ID).Msg("could not repair auto-start VM status")
			}
		}
		return
	}
	if len(current.Disks) == 0 && current.Disk == nil {
		s.logger.Warn().Str("vm_id", current.ID).Str("vm", current.Name).Msg("cannot auto-start VM without a disk")
		return
	}
	if err := s.startVM(ctx, current); err != nil {
		s.logger.Error().Err(err).Str("vm_id", current.ID).Str("vm", current.Name).Msg("could not auto-start VM")
		if _, statusErr := s.store.SetVMStatus(ctx, current.ID, store.StatusError); statusErr != nil {
			s.logger.Warn().Err(statusErr).Str("vm_id", current.ID).Msg("could not mark VM as failed")
		}
		return
	}
	if _, err := s.store.SetVMStatus(ctx, current.ID, store.StatusRunning); err != nil {
		s.logger.Warn().Err(err).Str("vm_id", current.ID).Msg("could not update auto-started VM status")
		return
	}
	s.logger.Info().Str("vm_id", current.ID).Str("vm", current.Name).Msg("VM auto-started from desired state")
}

// reconcileVMStatuses aligns stored VM status with live QEMU processes. It
// runs before the VPP wait so an API restart cannot leave a running VM marked
// stopped (or a stale "running" VM that is no longer alive).
func (s *Server) reconcileVMStatuses(ctx context.Context) error {
	if s.vms == nil {
		return nil
	}
	vms, err := s.store.ListVMs(ctx)
	if err != nil {
		return fmt.Errorf("list VMs: %w", err)
	}
	for _, vm := range vms {
		running := s.vms.Running(vm.ID)
		target := vm.Status
		switch {
		case running && vm.Status != store.StatusRunning:
			target = store.StatusRunning
		case !running && vm.Status == store.StatusRunning:
			target = store.StatusStopped
		}
		if target == vm.Status {
			continue
		}
		if _, err := s.store.SetVMStatus(ctx, vm.ID, target); err != nil {
			return fmt.Errorf("update VM %s status: %w", vm.ID, err)
		}
		s.logger.Info().
			Str("vm_id", vm.ID).
			Str("vm", vm.Name).
			Str("from", vm.Status).
			Str("to", target).
			Msg("VM status reconciled")
	}
	return nil
}

// reconcileLightVMStatuses aligns stored LightVM status with live QEMU
// processes after an API restart.
func (s *Server) reconcileLightVMStatuses(ctx context.Context) error {
	if s.lightvms == nil {
		return nil
	}
	vms, err := s.store.ListLightVMs(ctx)
	if err != nil {
		return fmt.Errorf("list LightVMs: %w", err)
	}
	for _, vm := range vms {
		if vm.GroupMemberID != nil {
			// The fleet worker owns group-member status and liveness. Do not
			// overwrite a start that the worker is driving.
			continue
		}
		running := s.lightvms.RunningLightVM(vm.ID)
		if vm.Ephemeral {
			if running {
				if vm.Status != store.StatusRunning {
					if _, err := s.store.SetLightVMStatus(ctx, vm.ID, store.StatusRunning); err != nil {
						return fmt.Errorf("update LightVM %s status: %w", vm.ID, err)
					}
				}
				continue
			}
			if s.lightvmCoordinator != nil && s.lightvmCoordinator.Busy(vm.ID) {
				continue
			}
			// A one-shot run that is not alive is finished: clean it up and
			// delete its definition so its disk/interface attachments are
			// released. Failed starts are kept by terminateEphemeralLightVM.
			if err := s.terminateEphemeralLightVM(ctx, vm); err != nil {
				s.logger.Warn().Err(err).Str("lightvm_id", vm.ID).
					Msg("could not terminate ephemeral LightVM during reconciliation")
			}
			continue
		}
		target := vm.Status
		switch {
		case running && vm.Status != store.StatusRunning:
			target = store.StatusRunning
		case !running && (vm.Status == store.StatusRunning || vm.Status == store.StatusStarting):
			target = store.StatusStopped
		}
		if target == vm.Status {
			continue
		}
		if _, err := s.store.SetLightVMStatus(ctx, vm.ID, target); err != nil {
			return fmt.Errorf("update LightVM %s status: %w", vm.ID, err)
		}
		s.logger.Info().
			Str("lightvm_id", vm.ID).
			Str("lightvm", vm.Name).
			Str("from", vm.Status).
			Str("to", target).
			Msg("LightVM status reconciled")
	}
	return nil
}

// autostartLightVMs applies the persisted desired power state after an API
// restart or host reboot with the server's configured autostart budget.
func (s *Server) autostartLightVMs(ctx context.Context) {
	batchSize, delay := s.autostartBudget()
	s.autostartLightVMsWithPacer(ctx, newAutostartPacer(batchSize, delay))
}

// autostartLightVMsWithPacer applies the persisted desired power state,
// consuming pacer for each LightVM launch. Already-running LightVMs only
// repair their status and do not consume budget.
func (s *Server) autostartLightVMsWithPacer(ctx context.Context, pacer *autostartPacer) {
	if s.lightvms == nil {
		return
	}
	vms, err := s.store.ListLightVMs(ctx)
	if err != nil {
		s.logger.Warn().Err(err).Msg("could not list LightVMs for auto-start")
		return
	}
	for _, vm := range vms {
		if ctx.Err() != nil {
			return
		}
		if vm.GroupMemberID != nil {
			continue
		}
		if vm.DesiredState != store.DesiredRunning {
			continue
		}
		if vm.Ephemeral {
			// A one-shot LightVM runs at most once. If QEMU survived the API
			// restart, keep it running; otherwise delete the finished run
			// instead of auto-starting a new one.
			if s.lightvms.RunningLightVM(vm.ID) {
				s.startAutostartLightVM(ctx, vm)
			} else if err := s.terminateEphemeralLightVM(ctx, vm); err != nil {
				s.logger.Warn().Err(err).Str("lightvm_id", vm.ID).
					Msg("could not terminate ephemeral LightVM during auto-start reconciliation")
			}
			continue
		}
		if !s.lightvms.RunningLightVM(vm.ID) && !pacer.wait(ctx) {
			return
		}
		s.startAutostartLightVM(ctx, vm)
	}
}

// startAutostartLightVM starts one desired-running LightVM under the start
// coordinator, rechecking the device limit, lifecycle generation, and desired
// state before launch. Failures mark the record as error and release prepared
// files unless QEMU could not be stopped.
func (s *Server) startAutostartLightVM(ctx context.Context, vm store.LightVM) {
	if s.lightvms.RunningLightVM(vm.ID) {
		if vm.Status != store.StatusRunning {
			_, _ = s.store.SetLightVMStatus(ctx, vm.ID, store.StatusRunning)
		}
		return
	}
	if len(vm.Disks)+len(vm.Interfaces)+len(vm.VirtioFSShares) > store.MaxLightVMDevices {
		_, _ = s.store.SetLightVMStatus(ctx, vm.ID, store.StatusError)
		_, _ = s.store.SetLightVMDesiredState(ctx, vm.ID, store.DesiredStopped)
		s.logger.Error().Str("lightvm_id", vm.ID).Int("disks", len(vm.Disks)).Int("interfaces", len(vm.Interfaces)).Msg("LightVM exceeds device limit; leaving it stopped")
		return
	}
	coordinator := s.lightvmCoordinator
	if coordinator == nil {
		coordinator = lightvm.NewStartCoordinator()
	}
	startCtx, done, err := coordinator.Begin(ctx, vm.ID)
	if err != nil {
		return
	}
	defer done()
	requestGeneration := vm.LifecycleGeneration
	prepared, err := s.lightvms.PrepareLightVM(startCtx, vm)
	if err != nil {
		s.logger.Error().Err(err).Str("lightvm_id", vm.ID).Msg("could not prepare LightVM autostart")
		return
	}
	cleanup := true
	defer func() {
		if cleanup {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			_ = s.lightvms.CleanupPreparedLightVM(cleanupCtx, prepared)
		}
	}()
	var plan qemu.StartPlan
	if s.startPlanner != nil {
		plan, err = s.startPlanner.PlanDisks(startCtx, vm.Disks)
		if err != nil {
			s.logger.Error().Err(err).Str("lightvm_id", vm.ID).Msg("could not plan LightVM disks")
			return
		}
	}
	s.runMu.Lock()
	current, err := s.store.GetLightVM(ctx, vm.ID)
	if err != nil {
		s.runMu.Unlock()
		return
	}
	if current.LifecycleGeneration != requestGeneration || current.DesiredState != store.DesiredRunning || startCtx.Err() != nil {
		s.runMu.Unlock()
		return
	}
	if s.lightvms.RunningLightVM(current.ID) {
		_, _ = s.store.SetLightVMStatus(ctx, current.ID, store.StatusRunning)
		s.runMu.Unlock()
		return
	}
	if err := s.lightvms.StartPreparedLightVM(startCtx, &prepared, current, plan); err != nil {
		if prepared.QEMUStarted {
			stopErr := s.lightvms.StopQEMULightVM(context.Background(), current.ID)
			if stopErr != nil || s.lightvms.RunningLightVM(current.ID) {
				cleanup = false
				s.logger.Error().Err(stopErr).Str("lightvm_id", current.ID).Msg("could not stop failed LightVM start; retaining its rootfs")
			}
		}
		_, _ = s.store.SetLightVMStatus(ctx, current.ID, store.StatusError)
		s.runMu.Unlock()
		s.logger.Error().Err(err).Str("lightvm_id", current.ID).Msg("could not start LightVM")
		return
	}
	cleanup = false
	_, _ = s.store.SetLightVMStatus(ctx, current.ID, store.StatusRunning)
	_, _ = s.store.SetLightVMDesiredState(ctx, current.ID, store.DesiredRunning)
	s.runMu.Unlock()
	s.logger.Info().Str("lightvm_id", current.ID).Str("lightvm", current.Name).Msg("LightVM auto-started from desired state")
}

// reconcileInfrastructureWithRetries retries a failed reconciliation up to
// three times with five-second pauses, returning the last error or ctx.Err when
// the context is canceled while waiting.
func (s *Server) reconcileInfrastructureWithRetries(ctx context.Context) error {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		lastErr = s.reconcileInfrastructure(ctx)
		if lastErr == nil {
			return nil
		}
		s.logger.Warn().Int("attempt", attempt).Err(lastErr).Msg("infrastructure reconciliation failed")
		if attempt == 3 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return lastErr
}

// watchVPP periodically checks the VPP binary API. A new API socket inode means
// VPP restarted; its in-memory state is gone, so rebuild bridge domains,
// vhost-user interfaces, NAT/BVIs, and VNF taps.
func (s *Server) watchVPP(ctx context.Context, initiallyDirty bool) {
	lastIdentity, _ := s.networks.Identity()
	healthy := true
	pendingReconcile := initiallyDirty
	pendingReset := false

	var reconcileDone chan struct{}
	var reconcileCancel context.CancelFunc
	var reconcileErr error
	var reconcileReset bool

	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			if reconcileCancel != nil {
				reconcileCancel()
			}
			return
		case <-timer.C:
			timer.Reset(vppWatchInterval)
		}

		// Collect a completed background reconcile.
		if reconcileDone != nil {
			select {
			case <-reconcileDone:
				if reconcileCancel != nil {
					reconcileCancel()
				}
				if reconcileErr != nil {
					s.logger.Error().Err(reconcileErr).Msg("VPP resource rebuild failed; will retry")
					pendingReconcile = true
				} else if reconcileReset {
					s.logger.Info().Msg("VPP infrastructure rebuilt after restart")
				}
				reconcileDone = nil
				reconcileCancel = nil
			default:
			}
		}

		reconnected := false
		pingCtx, cancel := context.WithTimeout(ctx, vppWatchInterval)
		pingErr := s.networks.Ping(pingCtx)
		identity, identityErr := s.networks.Identity()
		cancel()

		if pingErr != nil {
			if healthy {
				s.logger.Warn().Err(pingErr).Msg("VPP API unavailable; waiting for it to return")
			}
			healthy = false
			pendingReconcile = true
			pendingReset = true
			s.fleetReady.Store(false)
			s.fleetEpoch.Store(0)
			// Let the current worker finish instead of canceling it. Canceling
			// VPP API calls can leave half-created BVIs behind and race a new
			// worker creating the same BVI in the restarted VPP.
			continue
		}
		if !healthy {
			s.logger.Info().Msg("VPP API is reachable again")
			healthy = true
			pendingReconcile = true
			reconnected = true
		}
		if identityErr == nil && identity != "" {
			if lastIdentity != "" && identity != lastIdentity {
				s.logger.Warn().
					Str("old_identity", lastIdentity).
					Str("new_identity", identity).
					Msg("VPP restart detected; rebuilding VPP resources")
				pendingReconcile = true
				pendingReset = true
				s.fleetReady.Store(false)
				s.fleetEpoch.Store(0)
				reconnected = true
				// Do not cancel the in-flight worker here. Starting a second
				// worker while the first can still receive VPP API responses
				// causes duplicate BVI creation (VPP aborts on duplicate
				// 'bviN-tx' interface nodes).
			}
			lastIdentity = identity
		}
		if reconnected {
			go s.runVPPStartupScript()
		}
		s.startPendingVNFResync(ctx)

		if !pendingReconcile || !healthy || reconcileDone != nil {
			continue
		}

		doReset := pendingReset
		pendingReconcile = false
		pendingReset = false
		reconcileDone = make(chan struct{})
		reconcileReset = doReset
		reconcileErr = nil
		workCtx, workCancel := context.WithTimeout(ctx, 2*time.Minute)
		reconcileCancel = workCancel
		go func(done chan struct{}, reset bool, runCtx, autostartCtx context.Context) {
			defer close(done)
			if err := s.waitForVPPReady(runCtx, 15*time.Second); err != nil {
				reconcileErr = err
				return
			}
			if reset {
				s.resetRuntimeForVPPRestart(runCtx)
			}
			reconcileErr = s.reconcileInfrastructureWithRetries(runCtx)
			if reconcileErr == nil {
				s.triggerAutostart(autostartCtx)
			}
		}(reconcileDone, doReset, workCtx, ctx)
	}
}

// waitForVPPReady polls readiness every 200ms until VPP reports ready, the
// timeout expires, or ctx is canceled.
func (s *Server) waitForVPPReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if s.readiness != nil && s.readiness.Status().VPP.Ready {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("VPP readiness did not become ready")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// resetRuntimeForVPPRestart clears the tracked NAT44 running set and asks the
// VNF manager to drop runtimes whose VPP state is gone. It holds resourceMu so
// no provisioning overlaps the reset.
func (s *Server) resetRuntimeForVPPRestart(ctx context.Context) {
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	s.natMu.Lock()
	s.natRunning = make(map[int64]bool)
	s.natMu.Unlock()
	if s.vnfs != nil {
		if err := s.vnfs.ResetRuntime(ctx); err != nil {
			s.logger.Warn().Err(err).Msg("reset VNF runtime after VPP restart failed")
		}
	}
}

// ReconcileNetworks ensures every recorded Rookery Network has its VPP bridge
// domain, creating missing domains with their original DB-assigned IDs.
func (s *Server) ReconcileNetworks(ctx context.Context) error {
	if s.networks == nil {
		return nil
	}
	if blocked, _ := s.vppBlocked(); blocked {
		return nil
	}

	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()

	networks, err := s.store.ListNetworks(ctx)
	if err != nil {
		return fmt.Errorf("list networks for reconciliation: %w", err)
	}
	var errs []error
	for _, network := range networks {
		if network.BridgeDomainID == 0 {
			errs = append(errs, fmt.Errorf("network %s has no bridge domain ID", network.Name))
			continue
		}
		if err := s.networks.EnsureBridgeDomain(ctx, network.BridgeDomainID, network.Name); err != nil {
			errs = append(errs, fmt.Errorf("network %s: %w", network.Name, err))
			continue
		}
		if _, err := s.ensureNetworkVNFResources(ctx, network, network.IPv4Gateway); err != nil {
			errs = append(errs, fmt.Errorf("network %s VNF resources: %w", network.Name, err))
			continue
		}
		s.logger.Info().
			Str("network", network.Name).
			Uint32("bd_id", network.BridgeDomainID).
			Msg("network bridge domain ready")
	}
	return errors.Join(errs...)
}

// ReconcileVhostUsers finds or recreates the VPP side of every recorded
// vhost-user interface. VPP restarts remove these interfaces even though their
// socket files and database records remain.
func (s *Server) ReconcileVhostUsers(ctx context.Context) error {
	if s.networks == nil {
		return nil
	}
	if blocked, _ := s.vppBlocked(); blocked {
		return nil
	}

	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()

	interfaces, err := s.store.ListInterfaces(ctx)
	if err != nil {
		return fmt.Errorf("list interfaces for reconciliation: %w", err)
	}
	var errs []error
	for _, iface := range interfaces {
		network, err := s.store.GetNetwork(ctx, iface.NetworkID)
		if err != nil {
			errs = append(errs, fmt.Errorf("interface %s: %w", iface.Name, err))
			continue
		}
		socket, swIfIndex, err := s.networks.EnsureVhostUser(ctx, iface.Name, iface.MAC, network.BridgeDomainID)
		if err != nil {
			errs = append(errs, fmt.Errorf("interface %s: %w", iface.Name, err))
			continue
		}
		if err := s.bindNetworkInterface(ctx, network, swIfIndex); err != nil {
			errs = append(errs, fmt.Errorf("interface %s: %w", iface.Name, err))
			continue
		}
		changed := socket != iface.SocketPath || swIfIndex != iface.SwIfIndex
		if changed {
			updated, err := s.store.SetInterfaceRuntime(ctx, iface.ID, swIfIndex, socket)
			if err != nil {
				errs = append(errs, fmt.Errorf("interface %s: update runtime metadata: %w", iface.Name, err))
				continue
			}
			s.logger.Info().
				Str("interface", updated.Name).
				Str("network", updated.NetworkName).
				Uint32("sw_if_index", updated.SwIfIndex).
				Msg("vhost-user interface restored")
			if updated.AttachedVMID != nil && s.vms != nil && s.vms.Running(*updated.AttachedVMID) {
				s.logger.Warn().
					Str("interface", updated.Name).
					Str("vm", updated.AttachedVMName).
					Msg("running VM must be restarted to reconnect its restored vhost-user interface")
			}
		}
	}
	return errors.Join(errs...)
}

// ReconcileHostInterfaces recreates persisted host NIC takeovers after a VPP
// restart and refreshes their sw_if_index.
func (s *Server) ReconcileHostInterfaces(ctx context.Context) error {
	if s.nat == nil || s.networks == nil {
		return nil
	}
	records, err := s.store.ListHostInterfaceRecords(ctx)
	if err != nil {
		return fmt.Errorf("list host interfaces for reconciliation: %w", err)
	}
	var errs []error
	for _, record := range records {
		name, err := s.nat.EnsureHostInterface(ctx, record.NIC)
		if err != nil {
			s.logger.Warn().Str("nic", record.NIC).Err(err).Msg("host interface reconciliation failed")
			errs = append(errs, fmt.Errorf("host interface %s: %w", record.NIC, err))
			continue
		}
		if interfaces, err := s.networks.VPPInterfaces(ctx); err == nil {
			for _, iface := range interfaces {
				if iface.Name == name {
					if err := s.store.SetHostInterfaceRuntime(ctx, record.NIC, iface.SwIfIndex); err != nil {
						errs = append(errs, fmt.Errorf("host interface %s metadata: %w", record.NIC, err))
					}
					break
				}
			}
		}
	}
	return errors.Join(errs...)
}

// ReconcileNAT44s restores enabled NAT44 VNFs and their BVI/outside state.
func (s *Server) ReconcileNAT44s(ctx context.Context) error {
	if s.nat == nil {
		return nil
	}
	if blocked, _ := s.vppBlocked(); blocked {
		return nil
	}
	vnfs, err := s.store.ListVNFs(ctx, nil)
	if err != nil {
		return fmt.Errorf("list NAT44 VNFs for reconciliation: %w", err)
	}
	var errs []error
	for _, vnf := range vnfs {
		if vnf.Type != store.VNFTypeNAT44 || !vnf.Enabled || s.vnfRunning(ctx, vnf) {
			continue
		}
		if err := s.reconcileNAT44(ctx, vnf); err != nil {
			errs = append(errs, fmt.Errorf("NAT44 VNF %s: %w", vnf.Name, err))
		}
	}
	return errors.Join(errs...)
}

// reconcileNAT44 reactivates one enabled NAT44 VNF under resourceMu after
// reloading it, so a concurrent disable or delete is respected. Missing VNFs
// and VNFs that are already running are left alone.
func (s *Server) reconcileNAT44(ctx context.Context, vnf store.VNF) error {
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	current, err := s.store.GetVNF(ctx, vnf.ID)
	if errors.Is(err, store.ErrVNFNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reload NAT44 VNF: %w", err)
	}
	if !current.Enabled || s.vnfRunning(ctx, current) {
		return nil
	}
	activated, err := s.activateNAT44(ctx, current)
	if err != nil {
		return err
	}
	s.logger.Info().
		Str("vnf", activated.Name).
		Str("network", activated.NetworkName).
		Msg("NAT44 activated during startup reconciliation")
	return nil
}

// startPendingVNFResync launches at most one bounded resync pass. The VPP
// watcher calls it every tick; a hung daemon cannot block the watcher because
// the pass runs in its own goroutine with a timeout.
func (s *Server) startPendingVNFResync(ctx context.Context) {
	s.pendingVNFMu.Lock()
	queued := len(s.pendingVNFResync) > 0
	s.pendingVNFMu.Unlock()
	if !queued {
		return
	}
	s.resyncMu.Lock()
	if s.resyncing {
		s.resyncMu.Unlock()
		return
	}
	s.resyncing = true
	s.resyncMu.Unlock()
	go func() {
		defer func() {
			s.resyncMu.Lock()
			s.resyncing = false
			s.resyncMu.Unlock()
		}()
		resyncCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.ResyncPendingVNFs(resyncCtx); err != nil {
			s.logger.Debug().Err(err).Msg("VNF resync after daemon reconnect failed; will retry")
		}
	}()
}

// QueueVNFResync records a committed child write whose runtime could not be
// updated because the daemon was unreachable. The reconciler retries it once
// the daemon is reachable again.
func (s *Server) QueueVNFResync(vnf store.VNF) {
	if vnf.ID <= 0 {
		return
	}
	s.pendingVNFMu.Lock()
	if s.pendingVNFResync == nil {
		s.pendingVNFResync = make(map[int64]struct{})
	}
	s.pendingVNFResync[vnf.ID] = struct{}{}
	s.pendingVNFMu.Unlock()
}

// ResyncPendingVNFs reloads enabled VNFs whose last in-place update could not
// reach the daemon. It is safe to call periodically: entries are removed after
// a successful reload, a delete, or a disable, and failures remain queued.
func (s *Server) ResyncPendingVNFs(ctx context.Context) error {
	if s.vnfs == nil || s.store == nil {
		return nil
	}
	s.pendingVNFMu.Lock()
	ids := make([]int64, 0, len(s.pendingVNFResync))
	for id := range s.pendingVNFResync {
		ids = append(ids, id)
	}
	s.pendingVNFMu.Unlock()
	var errs []error
	for _, id := range ids {
		// Read, reload, and dequeue under resourceMu: a concurrent child or
		// parent write must not commit a newer config between this read and the
		// reload, or the stale snapshot would overwrite the newer runtime spec.
		s.resourceMu.Lock()
		vnf, err := s.store.GetVNF(ctx, id)
		if errors.Is(err, store.ErrVNFNotFound) {
			s.clearPendingVNFResync(id)
			s.resourceMu.Unlock()
			continue
		}
		if err != nil {
			s.resourceMu.Unlock()
			errs = append(errs, fmt.Errorf("VNF %d: %w", id, err))
			continue
		}
		if !vnf.Enabled {
			s.clearPendingVNFResync(id)
			s.resourceMu.Unlock()
			continue
		}
		reloadErr := s.vnfs.ReloadVNF(ctx, vnf)
		if reloadErr == nil {
			s.clearPendingVNFResync(id)
			s.resourceMu.Unlock()
			s.logger.Info().Int64("vnf_id", id).Str("type", vnf.Type).Msg("VNF resynced after the daemon became reachable")
			continue
		}
		s.resourceMu.Unlock()
		// A restarted daemon may have no desired spec at all; a reload then
		// returns NotFound forever. Re-ensure that VNF instead of retrying the
		// reload. Keep the queue entry: the next pass reloads the now-managed
		// runtime and clears it under the lock. Transient failures stay queued.
		if status.Code(reloadErr) != codes.NotFound {
			errs = append(errs, fmt.Errorf("VNF %s: %w", vnf.Name, reloadErr))
			continue
		}
		if reconcileErr := s.reconcileVNF(ctx, vnf, true); reconcileErr != nil {
			errs = append(errs, fmt.Errorf("VNF %s: reload: %v; re-ensure: %w", vnf.Name, reloadErr, reconcileErr))
		}
	}
	return errors.Join(errs...)
}

// clearPendingVNFResync removes one queued resync.
func (s *Server) clearPendingVNFResync(id int64) {
	s.pendingVNFMu.Lock()
	delete(s.pendingVNFResync, id)
	s.pendingVNFMu.Unlock()
}

// ReconcileVNFs starts every enabled VNF that is not currently running.
func (s *Server) ReconcileVNFs(ctx context.Context) error {
	if s.vnfs == nil || s.networks == nil {
		return nil
	}
	if blocked, _ := s.vppBlocked(); blocked {
		return nil
	}
	vnfs, err := s.store.ListVNFs(ctx, nil)
	if err != nil {
		return fmt.Errorf("list VNFs for reconciliation: %w", err)
	}

	s.vnfSpecsMu.Lock()
	ensureRunning := !s.vnfSpecsSynced
	s.vnfSpecsMu.Unlock()

	var errs []error
	for _, vnf := range vnfs {
		if !vnf.Enabled || vnf.Type == store.VNFTypeNAT44 {
			continue
		}
		if err := s.reconcileVNF(ctx, vnf, ensureRunning); err != nil {
			errs = append(errs, fmt.Errorf("VNF %s: %w", vnf.Name, err))
		}
	}
	result := errors.Join(errs...)
	if result == nil && ensureRunning {
		s.vnfSpecsMu.Lock()
		s.vnfSpecsSynced = true
		s.vnfSpecsMu.Unlock()
	}
	return result
}

// reconcileVNFBindings moves already-running VNF interfaces into their
// network's VRF. New/recreated interfaces are bound during activation; this
// covers VNFs that survived an API upgrade without a VPP restart.
func (s *Server) reconcileVNFBindings(ctx context.Context) error {
	if s.networks == nil || s.vnfs == nil {
		return nil
	}
	vnfs, err := s.store.ListVNFs(ctx, nil)
	if err != nil {
		return fmt.Errorf("list VNFs for VRF binding: %w", err)
	}
	var errs []error
	for _, vnf := range vnfs {
		if !vnf.Enabled || vnf.Type == store.VNFTypeNAT44 || !s.vnfs.Running(ctx, vnf) {
			continue
		}
		network, err := s.store.GetNetwork(ctx, vnf.NetworkID)
		if err != nil {
			errs = append(errs, fmt.Errorf("VNF %s network: %w", vnf.Name, err))
			continue
		}
		network, err = s.ensureNetworkRouteTable(ctx, network)
		if err != nil {
			errs = append(errs, fmt.Errorf("VNF %s: %w", vnf.Name, err))
			continue
		}
		for _, swIfIndex := range []uint32{vnf.TapSwIfIndex, vnf.MemifSwIfIndex} {
			if swIfIndex == 0 {
				continue
			}
			if err := s.bindNetworkInterface(ctx, network, swIfIndex); err != nil {
				errs = append(errs, fmt.Errorf("VNF %s: %w", vnf.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// reconcileVNF ensures one enabled VNF is running under resourceMu, reloading
// it, repairing or migrating legacy tap/memif runtimes, and starting or
// recreating it as needed. Existing runtimes are only re-synced when
// ensureRunning is set.
func (s *Server) reconcileVNF(ctx context.Context, vnf store.VNF, ensureRunning bool) error {
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()

	// The VNF may have been disabled/deleted while this reconciliation pass
	// was waiting for the resource lock.
	current, err := s.store.GetVNF(ctx, vnf.ID)
	if errors.Is(err, store.ErrVNFNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reload VNF: %w", err)
	}
	vnf = current
	if !vnf.Enabled {
		return nil
	}
	if s.vnfs.Running(ctx, vnf) {
		if !ensureRunning {
			return nil
		}
		return s.ensureRunningVNFSpec(ctx, vnf)
	}
	if s.memifDHCP && vnf.Type == store.VNFTypeDHCPv4 {
		network, err := s.store.GetNetwork(ctx, vnf.NetworkID)
		if err == nil && s.effectiveVNFTransport(network, vnf) == vnfTransportShared {
			updated, err := s.activateSharedVNF(ctx, vnf, network)
			if err != nil {
				return err
			}
			s.logger.Info().
				Str("vnf", updated.Name).
				Str("type", updated.Type).
				Str("memif", updated.MemifSocket).
				Str("address", updated.Config.BindIP).
				Msg("VNF restored on shared memif during reconciliation")
			return nil
		}
	}

	// The memif transport is now the default. Migrate an enabled DHCPv4 VNF
	// that still has tap-era runtime fields or an old memif socket path.
	if s.memifDHCP && vnf.Type == store.VNFTypeDHCPv4 &&
		(vnf.MemifSocket == "" || vnf.MemifSocket != s.memifSocketPath(vnf.ID) ||
			vnf.MemifHostName != vnfInterfaceName(vnf) ||
			vnf.TapHostName != "" || vnf.TapSwIfIndex != 0) {
		if err := s.stopVNF(ctx, vnf, false); err != nil {
			s.logger.Warn().Str("vnf", vnf.Name).Err(err).Msg("cleanup of old VNF runtime failed")
		}
		if vnf.MemifSocket != "" {
			_ = os.Remove(vnf.MemifSocket)
		}
		vnf.TapSwIfIndex = 0
		vnf.TapHostName = ""
		vnf.MemifSwIfIndex = 0
		vnf.MemifSocket = ""
		if _, err := s.store.UpdateVNFIdentity(ctx, vnf); err != nil {
			return fmt.Errorf("clear tap-era VNF runtime: %w", err)
		}
		activated, err := s.activateVNF(ctx, vnf)
		if err != nil {
			return err
		}
		s.logger.Info().
			Str("vnf", activated.Name).
			Str("type", activated.Type).
			Str("memif", activated.MemifSocket).
			Msg("VNF migrated to memif")
		return nil
	}

	if (vnf.MemifSwIfIndex > 0 || vnf.MemifSocket != "") && vnf.TapHostName == "" {
		if err := s.vnfs.StartMemif(ctx, vnf, vnf.MemifSocket, uint32(vnf.ID)); err == nil {
			s.logger.Info().
				Str("vnf", vnf.Name).
				Str("type", vnf.Type).
				Str("memif", vnf.MemifSocket).
				Msg("VNF runtime restored on memif")
			return nil
		} else {
			s.logger.Warn().
				Str("vnf", vnf.Name).
				Str("memif", vnf.MemifSocket).
				Err(err).
				Msg("VNF memif runtime could not be restored; recreating")
		}
		if err := s.stopVNF(ctx, vnf, false); err != nil {
			s.logger.Warn().Str("vnf", vnf.Name).Err(err).Msg("cleanup of stale VNF memif failed")
		}
		vnf.MemifSwIfIndex = 0
		vnf.MemifSocket = ""
		vnf.TapSwIfIndex = 0
		vnf.TapHostName = ""
		if _, err := s.store.UpdateVNFIdentity(ctx, vnf); err != nil {
			return fmt.Errorf("clear stale VNF memif: %w", err)
		}
	}

	if vnf.TapHostName != "" {
		if err := s.vnfs.Start(ctx, vnf, vnf.TapHostName); err == nil {
			s.logger.Info().
				Str("vnf", vnf.Name).
				Str("type", vnf.Type).
				Str("interface", vnf.TapHostName).
				Msg("VNF runtime restored")
			return nil
		} else {
			s.logger.Warn().
				Str("vnf", vnf.Name).
				Str("interface", vnf.TapHostName).
				Err(err).
				Msg("VNF runtime could not use its existing tap; recreating")
		}

		// Remove the old runtime and tap before provisioning a replacement.
		if err := s.stopVNF(ctx, vnf, false); err != nil {
			s.logger.Warn().Str("vnf", vnf.Name).Err(err).Msg("cleanup of stale VNF runtime failed")
		}
		vnf.TapSwIfIndex = 0
		vnf.TapHostName = ""
		if _, err := s.store.UpdateVNFIdentity(ctx, vnf); err != nil {
			return fmt.Errorf("clear stale VNF tap: %w", err)
		}
	}

	activated, err := s.activateVNF(ctx, vnf)
	if err != nil {
		return err
	}
	s.logger.Info().
		Str("vnf", activated.Name).
		Str("type", activated.Type).
		Str("interface", activated.TapHostName).
		Msg("VNF activated during startup reconciliation")
	return nil
}
