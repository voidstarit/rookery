import { useEffect, useState } from "preact/hooks";
import { api } from "../../shared/api";
import { showToast } from "../../shared/toast";
import { EntityLabels, useEntityLabels } from "../../shared/labels";
import { matchesWorkloadQuery } from "../../shared/filter";
import { ColumnPicker, useVisibleColumns } from "../../shared/columns";
import { BulkActionBar, SelectAllCheckbox } from "../../shared/selection";
import type {
  Disk,
  Media,
  StatusResponse,
  VirtualInterface,
  VM,
} from "../types";
import { formatMemory } from "../monitor";
import { formatByteSize } from "../../shared/format";
import { VMDialog } from "./VMDialog";
import { WorkloadMonitorDialog } from "../WorkloadMonitorDialog";
import { diskNeedsThinPool } from "./disk-predicates";
import { navigate, useRoute } from "../router";

const numberFormat = new Intl.NumberFormat();
const VM_COLUMNS = [
  { id: "status", label: "Status" },
  { id: "vcpus", label: "vCPU" },
  { id: "memory", label: "Memory" },
  { id: "cgroup", label: "Cgroup" },
  { id: "disks", label: "Disks" },
  { id: "boot", label: "Boot" },
  { id: "console", label: "Console" },
  { id: "network", label: "Network" },
  { id: "updated", label: "Updated" },
] as const;

/**
 * formatDate renders an ISO timestamp as a localized medium date and short time, returning an
 * em dash for missing or invalid values.
 */
function formatDate(value: string | undefined): string {
  if (!value) {
    return "—";
  }
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return "—";
  }
  return date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

/**
 * vmDisks returns the VM's disks array, falling back to the legacy single disk object and
 * otherwise an empty array.
 */
function vmDisks(vm: VM) {
  if (Array.isArray(vm.disks) && vm.disks.length > 0) {
    return vm.disks;
  }
  return vm.disk ? [vm.disk] : [];
}

/**
 * isVMActive reports whether the VM is running or transitioning to running, matching the row
 * Stop/Start toggle.
 */
function isVMActive(vm: VM): boolean {
  return vm.status === "running" || vm.status === "starting";
}

/**
 * VMsTab renders the VM inventory table with status, resource, disk, network, and console
 * columns plus create, start, stop, resume, edit, monitor, and delete actions. It gates creation
 * on VPP and thin-pool readiness, polls VMs every five seconds while the route is visible, and
 * opens edit and monitor dialogs from the URL.
 */
export function VMsTab() {
  const [vms, setVms] = useState<VM[]>([]);
  const [disks, setDisks] = useState<Disk[]>([]);
  const [media, setMedia] = useState<Media[]>([]);
  const [interfaces, setInterfaces] = useState<VirtualInterface[]>([]);
  const [thinPoolReady, setThinPoolReady] = useState(false);
  const [vppReady, setVppReady] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [filter, setFilter] = useState("");
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set());
  const [bulkBusy, setBulkBusy] = useState(false);
  const {
    visible: visibleColumns,
    toggleColumn,
    resetColumns,
  } = useVisibleColumns("rookery:ui:columns:vms", VM_COLUMNS);
  const [dialog, setDialog] = useState<{ vm: VM | null; readOnly: boolean } | null>(null);
  const [monitorVM, setMonitorVM] = useState<VM | null>(null);
  const entityLabels = useEntityLabels("vm");
  const route = useRoute();

  useEffect(() => {
    const valid = new Set(vms.map((vm) => vm.id));
    setSelectedIds((current) => {
      for (const id of current) {
        if (!valid.has(id)) {
          const next = new Set<string>();
          for (const item of current) {
            if (valid.has(item)) {
              next.add(item);
            }
          }
          return next;
        }
      }
      return current;
    });
  }, [vms]);

  useEffect(() => {
    if (route.segments[0] !== "vms") {
      setDialog(null);
      setMonitorVM(null);
      return;
    }
    const action = route.segments[1];
    const mode = route.segments[2];
    if (action === "new") {
      setMonitorVM(null);
      setDialog({ vm: null, readOnly: false });
      return;
    }
    if (action && action !== "new") {
      const vm = vms.find((item) => item.id === action);
      if (vm && (mode === "edit" || mode === "details")) {
        setMonitorVM(null);
        setDialog({ vm, readOnly: mode === "details" });
        return;
      }
      if (vm && mode === "monitor") {
        setDialog(null);
        setMonitorVM(vm);
        return;
      }
    }
    setDialog(null);
    setMonitorVM(null);
  }, [route.path, vms]);

  const publishVMs = (list: VM[]) => {
    setVms(list);
    window.dispatchEvent(new CustomEvent("rookery:vms-changed", { detail: list }));
  };

  const loadVMs = async (showErrors = true) => {
    try {
      const data = await api<VM[]>("/api/vms");
      publishVMs(Array.isArray(data) ? data : []);
      if (showErrors) {
        setError("");
      }
    } catch (err) {
      if (showErrors) {
        setError(err instanceof Error ? err.message : String(err));
      }
    }
  };

  const loadDisks = async () => {
    try {
      const data = await api<Disk[]>("/api/disks");
      setDisks(Array.isArray(data) ? data : []);
    } catch {
      setDisks([]);
    }
  };

  const loadMedia = async () => {
    try {
      const data = await api<Media[]>("/api/media");
      setMedia(Array.isArray(data) ? data : []);
    } catch {
      setMedia([]);
    }
  };

  const loadInterfaces = async () => {
    try {
      const data = await api<VirtualInterface[]>("/api/interfaces");
      setInterfaces(Array.isArray(data) ? data : []);
    } catch {
      setInterfaces([]);
    }
  };

  const loadStatus = async () => {
    try {
      const status = await api<StatusResponse>("/api/status");
      setThinPoolReady(Boolean(status.thin_pool?.ready));
      setVppReady(Boolean(status.vpp?.ready));
    } catch {
      setThinPoolReady(false);
      setVppReady(false);
    }
  };

  const refreshAll = async () => {
    setLoading(true);
    await Promise.allSettled([loadVMs(), loadDisks(), loadMedia(), loadInterfaces(), loadStatus()]);
    setLoading(false);
  };

  useEffect(() => {
    void refreshAll();

    const onDisksChanged = (event: Event) => {
      const detail = (event as CustomEvent<Disk[]>).detail;
      if (Array.isArray(detail)) {
        setDisks(detail);
      }
    };
    const onMediaChanged = (event: Event) => {
      const detail = (event as CustomEvent<Media[]>).detail;
      if (Array.isArray(detail)) {
        setMedia(detail);
      }
    };
    const onInterfacesChanged = (event: Event) => {
      const detail = (event as CustomEvent<VirtualInterface[]>).detail;
      if (Array.isArray(detail)) {
        setInterfaces(detail);
      }
    };
    const onReadiness = (event: Event) => {
      const detail = (event as CustomEvent<{ ready: boolean; thinPool?: boolean }>).detail;
      if (detail && typeof detail.thinPool === "boolean") {
        setThinPoolReady(detail.thinPool);
      }
    };
    const onVppReady = (event: Event) => {
      const detail = (event as CustomEvent<boolean>).detail;
      if (typeof detail === "boolean") {
        setVppReady(detail);
      }
    };
    const onTabChanged = (event: Event) => {
      if ((event as CustomEvent<string>).detail === "vms") {
        void refreshAll();
      }
    };
    const onAddVM = () => {
      navigate("/vms/new");
    };

    window.addEventListener("rookery:disks-changed", onDisksChanged);
    window.addEventListener("rookery:media-changed", onMediaChanged);
    window.addEventListener("rookery:interfaces-changed", onInterfacesChanged);
    window.addEventListener("rookery:readiness-changed", onReadiness);
    window.addEventListener("rookery:vpp-ready", onVppReady);
    window.addEventListener("rookery:tab-changed", onTabChanged);
    window.addEventListener("rookery:add-vm", onAddVM);

    return () => {
      window.removeEventListener("rookery:disks-changed", onDisksChanged);
      window.removeEventListener("rookery:media-changed", onMediaChanged);
      window.removeEventListener("rookery:interfaces-changed", onInterfacesChanged);
      window.removeEventListener("rookery:readiness-changed", onReadiness);
      window.removeEventListener("rookery:vpp-ready", onVppReady);
      window.removeEventListener("rookery:tab-changed", onTabChanged);
      window.removeEventListener("rookery:add-vm", onAddVM);
    };
    // The listeners use only state setters and stable API helpers.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    const count = `${vms.length} VM${vms.length === 1 ? "" : "s"}`;
    const topCount = document.getElementById("vm-count");
    if (topCount) {
      topCount.textContent = count;
    }
    const tabCount = document.getElementById("vm-tab-count");
    if (tabCount) {
      tabCount.textContent = String(vms.length);
    }
  }, [vms.length]);

  useEffect(() => {
    if (route.segments[0] !== "vms") {
      return;
    }
    const timer = window.setInterval(() => {
      if (!document.hidden) {
        void loadVMs(false);
      }
    }, 5000);
    return () => window.clearInterval(timer);
    // The poll only needs the current route; loadVMs uses current state and the shared API helper.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [route.path]);

  const freeDisks = disks.filter(
    (disk) => (disk.read_only || !disk.attached_vm_id) && !disk.is_template && !disk.deletion_state
  );
  const hasProvisionableDisk = freeDisks.some((disk) => !diskNeedsThinPool(disk));

  useEffect(() => {
    const newVM = document.getElementById("new-vm") as HTMLButtonElement | null;
    const hint = document.getElementById("new-vm-hint");
    if (!newVM || !hint) {
      return;
    }
    let message = "";
    if (!vppReady) {
      message = "VM creation is blocked until FD.io VPP is ready.";
    } else if (freeDisks.length === 0) {
      message = "Create an unattached disk on the Disks tab first.";
    } else if (!thinPoolReady && !hasProvisionableDisk) {
      message = "VM creation is blocked until the thin pool is ready or a non-LVM disk is available.";
    }
    newVM.disabled = message !== "";
    newVM.title = message;
    hint.textContent = message;
    hint.hidden = message === "";
  }, [freeDisks.length, hasProvisionableDisk, thinPoolReady, vppReady]);

  const openCreate = () => {
    if (!vppReady) {
      showToast("VM creation is blocked until FD.io VPP is ready.", true);
      return;
    }
    if (freeDisks.length === 0) {
      showToast("Create an unattached disk on the Disks tab first.", true);
      return;
    }
    if (!thinPoolReady && !hasProvisionableDisk) {
      showToast("The thin pool is not ready and no non-LVM disk is available.", true);
      return;
    }
    setDialog({ vm: null, readOnly: false });
    navigate("/vms/new");
  };

  const deleteVM = async (vm: VM) => {
    if (!window.confirm(`Delete "${vm.name}"?\n\nThis removes the inventory record only. The disk remains available.`)) {
      return;
    }
    try {
      await api(`/api/vms/${vm.id}`, { method: "DELETE" });
      setError("");
      showToast(`Deleted ${vm.name}`);
      await Promise.allSettled([loadVMs(), loadDisks(), loadInterfaces()]);
    } catch (err) {
      setError(`Could not delete ${vm.name}: ${err instanceof Error ? err.message : String(err)}`);
    }
  };

  const startVM = async (vm: VM) => {
    try {
      const updated = await api<VM>(`/api/vms/${vm.id}/start`, { method: "POST" });
      publishVMs(vms.map((item) => (item.id === updated.id ? updated : item)));
      setError("");
      showToast(`Started ${vm.name}`);
      void loadDisks();
    } catch (err) {
      setError(`Could not start ${vm.name}: ${err instanceof Error ? err.message : String(err)}`);
      void loadVMs();
    }
  };

  const stopVM = async (vm: VM) => {
    try {
      const updated = await api<VM>(`/api/vms/${vm.id}/stop`, { method: "POST" });
      publishVMs(vms.map((item) => (item.id === updated.id ? updated : item)));
      setError("");
      showToast(`Stopped ${vm.name}`);
      void loadDisks();
    } catch (err) {
      setError(`Could not stop ${vm.name}: ${err instanceof Error ? err.message : String(err)}`);
      void loadVMs();
    }
  };

  const resumeVM = async (vm: VM) => {
    try {
      const updated = await api<VM>(`/api/vms/${vm.id}/resume`, { method: "POST" });
      publishVMs(vms.map((item) => (item.id === updated.id ? updated : item)));
      setError("");
      showToast(`Resumed ${vm.name}`);
    } catch (err) {
      setError(`Could not resume ${vm.name}: ${err instanceof Error ? err.message : String(err)}`);
      void loadVMs();
    }
  };

  const openConsole = (vm: VM) => {
    if (!vm.console_enabled) {
      showToast("Console access is disabled. Edit the VM to enable it.", true);
      return;
    }
    if (vm.status !== "running") {
      showToast("Start the VM before opening its console.", true);
      return;
    }
    window.open(`/console.html?vm=${encodeURIComponent(vm.id)}`, "_blank", "noopener");
  };

  const filtering = filter.trim() !== "";
  const filteredVMs = vms.filter((vm) =>
    matchesWorkloadQuery(filter, {
      name: vm.name,
      description: vm.description,
      labels: entityLabels.labels[vm.id],
    })
  );
  const running = filteredVMs.filter((vm) => vm.status === "running").length;
  const summary =
    vms.length === 0
      ? loading
        ? "Loading instances…"
        : "No instances registered"
      : filtering
        ? `Showing ${filteredVMs.length} of ${vms.length} instance${
            vms.length === 1 ? "" : "s"
          } · ${running} running`
        : `${vms.length} instance${vms.length === 1 ? "" : "s"} · ${running} running`;
  const selectedVMs = vms.filter((vm) => selectedIds.has(vm.id));
  const startableSelected = selectedVMs.filter((vm) => !isVMActive(vm));
  const activeSelected = selectedVMs.filter(isVMActive);
  const restartableSelected = selectedVMs.filter((vm) => vm.status === "running");
  const pausedSelected = selectedVMs.filter((vm) =>
    Boolean(vm.run_state?.startsWith("paused"))
  );
  const allFilteredSelected =
    filteredVMs.length > 0 && filteredVMs.every((vm) => selectedIds.has(vm.id));
  const someFilteredSelected = filteredVMs.some((vm) => selectedIds.has(vm.id));

  const toggleVMSelection = (id: string, checked: boolean) => {
    setSelectedIds((current) => {
      const next = new Set(current);
      if (checked) {
        next.add(id);
      } else {
        next.delete(id);
      }
      return next;
    });
  };

  const toggleFilteredVMs = (checked: boolean) => {
    setSelectedIds((current) => {
      const next = new Set(current);
      for (const vm of filteredVMs) {
        if (checked) {
          next.add(vm.id);
        } else {
          next.delete(vm.id);
        }
      }
      return next;
    });
  };

  const runBulkVMOperation = async (
    action: "start" | "stop" | "resume" | "restart",
    targets: VM[]
  ) => {
    if (targets.length === 0 || bulkBusy) {
      return;
    }
    const verbs = {
      start: { present: "start", past: "Started" },
      stop: { present: "stop", past: "Stopped" },
      resume: { present: "resume", past: "Resumed" },
      restart: { present: "restart", past: "Restarted" },
    } as const;
    const verb = verbs[action];
    setBulkBusy(true);
    setError("");
    try {
      const results = await Promise.allSettled(
        targets.map(async (vm) => {
          if (action === "restart") {
            await api<VM>(`/api/vms/${vm.id}/stop`, { method: "POST" });
            return api<VM>(`/api/vms/${vm.id}/start`, { method: "POST" });
          }
          return api<VM>(`/api/vms/${vm.id}/${action}`, { method: "POST" });
        })
      );
      const updated = new Map<string, VM>();
      const failures: unknown[] = [];
      results.forEach((result, index) => {
        if (result.status === "fulfilled") {
          updated.set(targets[index].id, result.value);
        } else {
          failures.push(result.reason);
        }
      });
      if (updated.size > 0) {
        publishVMs(vms.map((item) => updated.get(item.id) ?? item));
      }
      await Promise.allSettled(
        updated.size > 0 ? [loadVMs(false), loadDisks()] : [loadVMs(false)]
      );
      if (failures.length > 0) {
        const detail = failures[0] instanceof Error ? failures[0].message : String(failures[0]);
        setError(
          `Could not ${verb.present} ${failures.length} of ${targets.length} VM${
            targets.length === 1 ? "" : "s"
          }: ${detail}`
        );
      }
      if (updated.size > 0) {
        showToast(`${verb.past} ${updated.size} VM${updated.size === 1 ? "" : "s"}`);
      }
    } finally {
      setBulkBusy(false);
    }
  };

  const deleteSelectedVMs = async () => {
    const targets = selectedVMs;
    if (targets.length === 0 || bulkBusy) {
      return;
    }
    const label = `${targets.length} VM${targets.length === 1 ? "" : "s"}`;
    if (
      !window.confirm(
        `Delete ${label}?\n\nThis removes the inventory records only. Attached disks remain available.`
      )
    ) {
      return;
    }
    setBulkBusy(true);
    setError("");
    try {
      const results = await Promise.allSettled(
        targets.map((vm) => api(`/api/vms/${vm.id}`, { method: "DELETE" }))
      );
      const deleted = new Set<string>();
      const failed = new Set<string>();
      let firstFailure: unknown;
      results.forEach((result, index) => {
        if (result.status === "fulfilled") {
          deleted.add(targets[index].id);
        } else {
          failed.add(targets[index].id);
          if (firstFailure === undefined) {
            firstFailure = result.reason;
          }
        }
      });
      if (deleted.size > 0) {
        publishVMs(vms.filter((vm) => !deleted.has(vm.id)));
      }
      setSelectedIds(failed);
      await Promise.allSettled([loadVMs(false), loadDisks(), loadInterfaces()]);
      if (failed.size > 0) {
        const detail =
          firstFailure instanceof Error ? firstFailure.message : String(firstFailure);
        setError(
          `Could not delete ${failed.size} of ${targets.length} VM${
            targets.length === 1 ? "" : "s"
          }: ${detail}`
        );
      }
      if (deleted.size > 0) {
        showToast(`Deleted ${deleted.size} VM${deleted.size === 1 ? "" : "s"}`);
      }
    } finally {
      setBulkBusy(false);
    }
  };

  return (
    <>
      <section class="panel" aria-labelledby="inventory-heading">
        <div class="panel-head">
          <div>
            <h2 id="inventory-heading">Inventory</h2>
            <p class="panel-subtitle">{summary}</p>
          </div>
          <div class="list-controls">
            <input
              class="filter-input"
              type="search"
              aria-label="Filter VMs by name or label"
              placeholder="Filter by name or label…"
              value={filter}
              disabled={vms.length === 0}
              onInput={(event) => setFilter(event.currentTarget.value)}
            />
            <ColumnPicker
              options={VM_COLUMNS}
              visible={visibleColumns}
              onToggle={toggleColumn}
              onReset={resetColumns}
            />
            <button class="button ghost" type="button" disabled={loading} onClick={() => void refreshAll()}>
              {loading ? "Refreshing…" : "Refresh"}
            </button>
          </div>
        </div>

        {error ? (
          <div class="banner" role="alert">
            {error}
          </div>
        ) : null}

        <BulkActionBar
          selectedCount={selectedVMs.length}
          busy={bulkBusy}
          onClear={() => setSelectedIds(new Set())}
        >
          <button
            class="button ghost"
            type="button"
            disabled={bulkBusy || startableSelected.length === 0}
            title={
              startableSelected.length === 0
                ? "No selected VMs can be started."
                : ""
            }
            onClick={() => void runBulkVMOperation("start", startableSelected)}
          >
            Start{startableSelected.length > 0 ? ` (${startableSelected.length})` : ""}
          </button>
          <button
            class="button ghost"
            type="button"
            disabled={bulkBusy || activeSelected.length === 0}
            title={
              activeSelected.length === 0 ? "No selected VMs are running." : ""
            }
            onClick={() => void runBulkVMOperation("stop", activeSelected)}
          >
            Stop{activeSelected.length > 0 ? ` (${activeSelected.length})` : ""}
          </button>
          <button
            class="button ghost"
            type="button"
            disabled={bulkBusy || restartableSelected.length === 0}
            title={
              restartableSelected.length === 0
                ? "No selected VMs are running to restart."
                : ""
            }
            onClick={() => void runBulkVMOperation("restart", restartableSelected)}
          >
            Restart{restartableSelected.length > 0 ? ` (${restartableSelected.length})` : ""}
          </button>
          {pausedSelected.length > 0 ? (
            <button
              class="button ghost"
              type="button"
              disabled={bulkBusy}
              onClick={() => void runBulkVMOperation("resume", pausedSelected)}
            >
              Resume ({pausedSelected.length})
            </button>
          ) : null}
          <button
            class="button ghost danger"
            type="button"
            disabled={bulkBusy}
            onClick={() => void deleteSelectedVMs()}
          >
            Delete ({selectedVMs.length})
          </button>
        </BulkActionBar>

        {vms.length > 0 && filteredVMs.length > 0 ? (
          <div class="mobile-select-bar">
            <label class="checkbox-row">
              <SelectAllCheckbox
                checked={allFilteredSelected}
                indeterminate={someFilteredSelected && !allFilteredSelected}
                disabled={filteredVMs.length === 0}
                label="Select all visible VMs"
                onChange={toggleFilteredVMs}
              />
              <span>Select all visible ({filteredVMs.length})</span>
            </label>
          </div>
        ) : null}

        <div class="table-wrap">
          {vms.length > 0 && filteredVMs.length === 0 ? (
            <div class="empty">
              <div class="empty-mark" aria-hidden="true">
                ⌕
              </div>
              <h3>No matching VMs</h3>
              <p>No VM names, descriptions, or labels match “{filter.trim()}”.</p>
              <button class="button ghost" type="button" onClick={() => setFilter("")}>
                Clear filter
              </button>
            </div>
          ) : vms.length > 0 ? (
            <table class="responsive-table">
              <thead>
                <tr>
                  <th scope="col" class="selection-col">
                    <SelectAllCheckbox
                      checked={allFilteredSelected}
                      indeterminate={someFilteredSelected && !allFilteredSelected}
                      disabled={filteredVMs.length === 0}
                      label="Select all visible VMs"
                      onChange={toggleFilteredVMs}
                    />
                  </th>
                  <th scope="col">Name</th>
                  {visibleColumns.has("status") ? <th scope="col">Status</th> : null}
                  {visibleColumns.has("vcpus") ? <th scope="col">vCPU</th> : null}
                  {visibleColumns.has("memory") ? <th scope="col">Memory</th> : null}
                  {visibleColumns.has("cgroup") ? <th scope="col">Cgroup</th> : null}
                  {visibleColumns.has("disks") ? <th scope="col">Disks</th> : null}
                  {visibleColumns.has("boot") ? <th scope="col">Boot</th> : null}
                  {visibleColumns.has("console") ? <th scope="col">Console</th> : null}
                  {visibleColumns.has("network") ? <th scope="col">Network</th> : null}
                  {visibleColumns.has("updated") ? (
                    <th scope="col" class="hide-sm">
                      Updated
                    </th>
                  ) : null}
                  <th scope="col" class="row-actions-col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {filteredVMs.map((vm) => {
                  const disksForVM = vmDisks(vm);
                  const bootMedia = media.find((item) => item.id === vm.boot_media_id) || vm.boot_media;
                  const vmInterfaces = Array.isArray(vm.interfaces) ? vm.interfaces : [];
                  const active = isVMActive(vm);
                  const paused = Boolean(vm.run_state?.startsWith("paused"));
                  const selected = selectedIds.has(vm.id);
                  return (
                    <tr key={vm.id} class={selected ? "selected-row" : undefined}>
                      <td class="selection-col">
                        <input
                          class="selection-checkbox"
                          type="checkbox"
                          aria-label={`Select ${vm.name}`}
                          checked={selected}
                          onChange={(event) =>
                            toggleVMSelection(vm.id, event.currentTarget.checked)
                          }
                        />
                      </td>
                      <td class="cell-primary">
                        <span class="vm-name">{vm.name}</span>
                        {vm.description ? (
                          <span class="vm-description" title={vm.description}>
                            {vm.description}
                          </span>
                        ) : null}
                        <EntityLabels
                          entityType="vm"
                          entityID={vm.id}
                          name={vm.name}
                          labels={entityLabels.labels[vm.id]}
                          onSaved={(labels) => entityLabels.setEntityLabels(vm.id, labels)}
                        />
                      </td>
                      {visibleColumns.has("status") ? (
                        <td class="cell-status">
                          <span class="status-badge" data-status={paused ? "paused" : vm.status}>
                            {paused ? vm.run_state : vm.status}
                          </span>
                        </td>
                      ) : null}
                      {visibleColumns.has("vcpus") ? (
                        <td class="mono" data-label="vCPU">{numberFormat.format(vm.vcpus)}</td>
                      ) : null}
                      {visibleColumns.has("memory") ? (
                        <td class="mono" data-label="Memory">{formatMemory(vm.memory_mb)}</td>
                      ) : null}
                      {visibleColumns.has("cgroup") ? (
                        <td
                          class={vm.cgroup_class ? "mono" : "mono muted"}
                          data-label="Cgroup"
                          title={vm.cgroup_class ? `Cgroup class: ${vm.cgroup_class}` : "Shared cgroup"}
                        >
                          {vm.cgroup_class || "shared"}
                        </td>
                      ) : null}
                      {visibleColumns.has("disks") ? (
                        <td
                          class={disksForVM.length ? "mono" : "mono muted"}
                          data-label="Disks"
                          title={
                            disksForVM.length
                              ? disksForVM
                                  .map(
                                    (disk) =>
                                      `${disk.name} · ${formatByteSize(
                                        disk.size_bytes || disk.size_gb * 1024 ** 3
                                      )}`
                                  )
                                  .join(", ")
                              : undefined
                          }
                        >
                          {disksForVM.length ? disksForVM.map((disk) => disk.name).join(", ") : "—"}
                        </td>
                      ) : null}
                      {visibleColumns.has("boot") ? (
                        <td
                          class={bootMedia ? "mono" : "mono muted"}
                          data-label="Boot"
                          title={bootMedia?.path || undefined}
                        >
                          {bootMedia ? bootMedia.name : "disk"}
                        </td>
                      ) : null}
                      {visibleColumns.has("console") ? (
                        <td class={vm.console_enabled ? "mono" : "mono muted"} data-label="Console">
                          {vm.console_enabled ? "enabled" : "disabled"}
                        </td>
                      ) : null}
                      {visibleColumns.has("network") ? (
                        <td
                          class={vmInterfaces.length ? "mono" : "mono muted"}
                          data-label="Network"
                          title={
                            vmInterfaces.length
                              ? vmInterfaces
                                  .map((iface) => `${iface.name} (${iface.network_name})`)
                                  .join(", ")
                              : undefined
                          }
                        >
                          {vmInterfaces.length
                            ? vmInterfaces.map((iface) => iface.network_name || iface.name).join(", ")
                            : "none"}
                        </td>
                      ) : null}
                      {visibleColumns.has("updated") ? (
                        <td class="updated hide-sm" data-label="Updated">{formatDate(vm.updated_at)}</td>
                      ) : null}
                      <td class="row-actions-col">
                        <div class="actions">
                          <button
                            class={active ? "row-action danger" : "row-action"}
                            type="button"
                            onClick={() => (active ? void stopVM(vm) : void startVM(vm))}
                          >
                            {active ? "Stop" : "Start"}
                          </button>
                          {paused ? (
                            <button class="row-action" type="button" onClick={() => void resumeVM(vm)}>
                              Resume
                            </button>
                          ) : null}
                          <button
                            class="row-action"
                            type="button"
                            disabled={!vm.console_enabled || vm.status !== "running"}
                            title={
                              !vm.console_enabled
                                ? "Console access is disabled. Edit the VM to enable it."
                                : vm.status !== "running"
                                  ? "Start the VM to open its console."
                                  : ""
                            }
                            onClick={() => openConsole(vm)}
                          >
                            Console
                          </button>
                          <button class="row-action" type="button" onClick={() => navigate(`/vms/${vm.id}/monitor`)}>
                            Monitor
                          </button>
                          {active ? (
                            <button
                              class="row-action"
                              type="button"
                              onClick={() => navigate(`/vms/${vm.id}/details`)}
                            >
                              Details
                            </button>
                          ) : null}
                          <button class="row-action" type="button" onClick={() => navigate(`/vms/${vm.id}/edit`)}>
                            Edit
                          </button>
                          <button class="row-action danger" type="button" onClick={() => void deleteVM(vm)}>
                            Delete
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          ) : (
            <div class="empty">
              <div class="empty-mark" aria-hidden="true">
                ⬡
              </div>
              <h3>No virtual machines yet</h3>
              <p>Create the first instance to start building out this host.</p>
              <button
                class="button primary"
                type="button"
                disabled={freeDisks.length === 0}
                title={
                  freeDisks.length === 0
                    ? "Create an unattached disk on the Disks tab first."
                    : ""
                }
                onClick={openCreate}
              >
                Create a VM
              </button>
            </div>
          )}
        </div>
      </section>

      {dialog ? (
        <VMDialog
          key={dialog.vm ? `${dialog.readOnly ? "details" : "edit"}-${dialog.vm.id}` : "new"}
          vm={dialog.vm}
          disks={disks}
          media={media}
          interfaces={interfaces}
          thinPoolReady={thinPoolReady}
          vppReady={vppReady}
          readOnly={dialog.readOnly}
          onClose={() => {
            setDialog(null);
            navigate("/vms", true);
          }}
          onSaved={(saved) => {
            setDialog(null);
            navigate("/vms", true);
            setError("");
            showToast(`${dialog.vm ? "Saved" : "Created"} ${saved.name}`);
            void Promise.allSettled([loadVMs(), loadDisks(), loadInterfaces()]);
          }}
        />
      ) : null}

      {monitorVM ? (
        <WorkloadMonitorDialog
          key={`monitor-${monitorVM.id}`}
          kind="VM"
          id={monitorVM.id}
          name={monitorVM.name}
          memoryMB={monitorVM.memory_mb}
          onClose={() => {
            setMonitorVM(null);
            navigate("/vms", true);
          }}
        />
      ) : null}
    </>
  );
}
