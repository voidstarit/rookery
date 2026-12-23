import { useEffect, useState } from "preact/hooks";
import { api } from "../../shared/api";
import { EntityLabels, useEntityLabels } from "../../shared/labels";
import { matchesWorkloadQuery } from "../../shared/filter";
import { ColumnPicker, useVisibleColumns } from "../../shared/columns";
import { BulkActionBar, SelectAllCheckbox } from "../../shared/selection";
import { showToast } from "../../shared/toast";
import type {
  Disk,
  LightVM,
  LightVMInitramfs,
  LightVMKernel,
  StatusResponse,
  VirtualInterface,
} from "../types";
import { navigate, useRoute } from "../router";
import { WorkloadMonitorDialog } from "../WorkloadMonitorDialog";
import {
  ArtifactDialog,
  type LightVMArtifact,
  type LightVMArtifactKind,
} from "./ArtifactDialog";
import { LightVMDialog } from "./LightVMDialog";
import { TemplatesTab } from "./TemplatesTab";
import { GroupsTab } from "./GroupsTab";

const SECTIONS = [
  { id: "kernels", label: "Kernels" },
  { id: "initramfs", label: "Initramfs" },
  { id: "instances", label: "LightVMs" },
  { id: "templates", label: "Templates" },
  { id: "groups", label: "Groups" },
] as const;

type Section = (typeof SECTIONS)[number]["id"];

const LIGHTVM_COLUMNS = [
  { id: "status", label: "Status" },
  { id: "resources", label: "Resources" },
  { id: "boot", label: "Boot images" },
  { id: "image", label: "Container image" },
  { id: "workload", label: "Workload" },
  { id: "interfaces", label: "Interfaces" },
  { id: "updated", label: "Updated" },
] as const;

/**
 * formatBytes renders a byte count in B, KB, MB, or GB, dropping the decimal for exact multiples.
 */
function formatBytes(bytes: number): string {
  const value = Number(bytes) || 0;
  if (value >= 1024 ** 3) {
    return `${(value / 1024 ** 3).toFixed(value % 1024 ** 3 === 0 ? 0 : 1)} GB`;
  }
  if (value >= 1024 ** 2) {
    return `${(value / 1024 ** 2).toFixed(value % 1024 ** 2 === 0 ? 0 : 1)} MB`;
  }
  if (value >= 1024) {
    return `${(value / 1024).toFixed(value % 1024 === 0 ? 0 : 1)} KB`;
  }
  return `${value} B`;
}

/**
 * formatDate renders a timestamp with a medium date and short time, or an em dash when unset or
 * invalid.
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
 * sortArtifacts returns a copy of the list sorted by name, ignoring case and mutating nothing.
 */
function sortArtifacts<T extends { name: string }>(items: T[]): T[] {
  return [...items].sort((a, b) =>
    a.name.localeCompare(b.name, undefined, { sensitivity: "base" })
  );
}

/**
 * sectionFor maps an artifact kind to the sub-tab section that lists it.
 */
function sectionFor(kind: LightVMArtifactKind): Section {
  return kind === "kernel" ? "kernels" : "initramfs";
}

/**
 * endpointFor returns the REST collection path for a kernel or initramfs artifact kind.
 */
function endpointFor(kind: LightVMArtifactKind): string {
  return kind === "kernel" ? "/api/lightvm/kernels" : "/api/lightvm/initramfs";
}

/**
 * isLightVMRunning reports whether a LightVM is running or transitioning to running, matching the
 * row Start/Stop toggle.
 */
function isLightVMRunning(vm: LightVM): boolean {
  return vm.status === "running" || vm.status === "starting";
}

/**
 * lightVMNeedsRuntimeTools reports whether starting a LightVM requires buildah and virtiofsd for
 * its container image or virtiofs shares.
 */
function lightVMNeedsRuntimeTools(vm: LightVM): boolean {
  const shares = Array.isArray(vm.virtiofs_shares) ? vm.virtiofs_shares : [];
  return Boolean(vm.image) || shares.length > 0;
}

/**
 * LightVMTab renders the LightVM inventory as kernels, initramfs, and instance sub-tabs, refreshing
 * on mount and when the lightvm tab becomes active; it opens the artifact and instance dialogs from
 * the route, starts, stops, and opens consoles for instances, and mirrors changes as rookery:*
 * events.
 */
export function LightVMTab() {
  const [kernels, setKernels] = useState<LightVMKernel[]>([]);
  const [initramfs, setInitramfs] = useState<LightVMInitramfs[]>([]);
  const [lightvms, setLightVMs] = useState<LightVM[]>([]);
  const [interfaces, setInterfaces] = useState<VirtualInterface[]>([]);
  const [disks, setDisks] = useState<Disk[]>([]);
  const [section, setSection] = useState<Section>("kernels");
  const [loading, setLoading] = useState(true);
  const [kernelError, setKernelError] = useState("");
  const [initramfsError, setInitramfsError] = useState("");
  const [lightVMError, setLightVMError] = useState("");
  const [lightVMAction, setLightVMAction] = useState("");
  const [lightVMFilter, setLightVMFilter] = useState("");
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set());
  const [bulkBusy, setBulkBusy] = useState(false);
  const {
    visible: visibleColumns,
    toggleColumn,
    resetColumns,
  } = useVisibleColumns("rookery:ui:columns:lightvm", LIGHTVM_COLUMNS);
  const [runtimeStatus, setRuntimeStatus] = useState<StatusResponse["lightvm"] | null>(null);
  const [dialog, setDialog] = useState<{
    kind: LightVMArtifactKind;
    artifact: LightVMArtifact | null;
  } | null>(null);
  const [lightVMDialog, setLightVMDialog] = useState<{
    vm: LightVM | null;
    readOnly: boolean;
  } | null>(null);
  const [monitorVM, setMonitorVM] = useState<LightVM | null>(null);
  const kernelLabels = useEntityLabels("lightvm_kernel");
  const initramfsLabels = useEntityLabels("lightvm_initramfs");
  const lightVMLabels = useEntityLabels("lightvm");
  const route = useRoute();

  const publishKernels = (list: LightVMKernel[]) => {
    setKernels(list);
    window.dispatchEvent(new CustomEvent("rookery:lightvm-kernels-changed", { detail: list }));
  };

  const publishInitramfs = (list: LightVMInitramfs[]) => {
    setInitramfs(list);
    window.dispatchEvent(
      new CustomEvent("rookery:lightvm-initramfs-changed", { detail: list })
    );
  };

  const publishLightVMs = (list: LightVM[]) => {
    setLightVMs(list);
    window.dispatchEvent(new CustomEvent("rookery:lightvm-instances-changed", { detail: list }));
  };

  const loadKernels = async (showErrors = true) => {
    try {
      const data = await api<LightVMKernel[]>("/api/lightvm/kernels");
      publishKernels(sortArtifacts(Array.isArray(data) ? data : []));
      if (showErrors) {
        setKernelError("");
      }
    } catch (err) {
      if (showErrors) {
        setKernelError(err instanceof Error ? err.message : String(err));
      }
    }
  };

  const loadInitramfs = async (showErrors = true) => {
    try {
      const data = await api<LightVMInitramfs[]>("/api/lightvm/initramfs");
      publishInitramfs(sortArtifacts(Array.isArray(data) ? data : []));
      if (showErrors) {
        setInitramfsError("");
      }
    } catch (err) {
      if (showErrors) {
        setInitramfsError(err instanceof Error ? err.message : String(err));
      }
    }
  };

  const loadLightVMs = async (showErrors = true) => {
    try {
      const data = await api<LightVM[]>("/api/lightvm/instances");
      publishLightVMs(sortArtifacts(Array.isArray(data) ? data : []));
      if (showErrors) {
        setLightVMError("");
      }
    } catch (err) {
      if (showErrors) {
        setLightVMError(err instanceof Error ? err.message : String(err));
      }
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

  const loadDisks = async () => {
    try {
      const data = await api<Disk[]>("/api/disks");
      setDisks(Array.isArray(data) ? data : []);
    } catch {
      setDisks([]);
    }
  };

  const loadRuntimeStatus = async () => {
    try {
      const status = await api<StatusResponse>("/api/status");
      setRuntimeStatus(status.lightvm ?? null);
    } catch {
      setRuntimeStatus(null);
    }
  };

  const refresh = async () => {
    setLoading(true);
    await Promise.allSettled([
      loadKernels(),
      loadInitramfs(),
      loadLightVMs(),
      loadInterfaces(),
      loadDisks(),
      loadRuntimeStatus(),
    ]);
    setLoading(false);
  };

  useEffect(() => {
    void refresh();

    const onTabChanged = (event: Event) => {
      if ((event as CustomEvent<string>).detail === "lightvm") {
        void refresh();
      }
    };
    const onAddKernel = () => navigate("/lightvm/kernels/new");
    const onAddInitramfs = () => navigate("/lightvm/initramfs/new");
    const onAddLightVM = () => navigate("/lightvm/instances/new");

    window.addEventListener("rookery:tab-changed", onTabChanged);
    window.addEventListener("rookery:add-lightvm-kernel", onAddKernel);
    window.addEventListener("rookery:add-lightvm-initramfs", onAddInitramfs);
    window.addEventListener("rookery:add-lightvm-instance", onAddLightVM);
    return () => {
      window.removeEventListener("rookery:tab-changed", onTabChanged);
      window.removeEventListener("rookery:add-lightvm-kernel", onAddKernel);
      window.removeEventListener("rookery:add-lightvm-initramfs", onAddInitramfs);
      window.removeEventListener("rookery:add-lightvm-instance", onAddLightVM);
    };
    // The listeners use only state setters and stable API helpers.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    const valid = new Set(lightvms.map((vm) => vm.id));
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
  }, [lightvms]);

  useEffect(() => {
    const [root, second, third, fourth] = route.segments;
    if (root !== "lightvm") {
      setDialog(null);
      setLightVMDialog(null);
      setMonitorVM(null);
      return;
    }

    if (second && SECTIONS.some((item) => item.id === second)) {
      setSection(second as Section);
    } else {
      setSection("kernels");
    }

    if (second === "instances") {
      setDialog(null);
      if (third === "new") {
        setMonitorVM(null);
        setLightVMDialog({ vm: null, readOnly: false });
        return;
      }
      if (third && (fourth === "edit" || fourth === "details")) {
        const vm = lightvms.find((item) => item.id === third);
        if (vm) {
          setMonitorVM(null);
          setLightVMDialog({ vm, readOnly: fourth === "details" });
          return;
        }
      }
      if (third && fourth === "monitor") {
        const vm = lightvms.find((item) => item.id === third);
        if (vm) {
          setLightVMDialog(null);
          setMonitorVM(vm);
          return;
        }
      }
      setLightVMDialog(null);
      setMonitorVM(null);
      return;
    }

    setLightVMDialog(null);
    setMonitorVM(null);
    if ((second === "kernels" || second === "initramfs") && third === "new") {
      setDialog({
        kind: second === "kernels" ? "kernel" : "initramfs",
        artifact: null,
      });
      return;
    }
    if (
      third &&
      fourth === "edit" &&
      (second === "kernels" || second === "initramfs")
    ) {
      const items: LightVMArtifact[] = second === "kernels" ? kernels : initramfs;
      const artifact = items.find((item) => String(item.id) === third);
      if (artifact) {
        setDialog({
          kind: second === "kernels" ? "kernel" : "initramfs",
          artifact,
        });
        return;
      }
    }
    setDialog(null);
  }, [route.path, kernels, initramfs, lightvms]);

  useEffect(() => {
    const count = document.getElementById("lightvm-tab-count");
    if (count) {
      count.textContent = String(lightvms.length);
    }
  }, [lightvms.length]);

  const removeArtifact = async (
    kind: LightVMArtifactKind,
    artifact: LightVMArtifact
  ) => {
    const noun = kind === "kernel" ? "kernel" : "initramfs";
    const detail = artifact.managed
      ? "The uploaded file is deleted from the Rookery host."
      : "The file on the host is left in place.";
    if (!window.confirm(`Delete ${noun} "${artifact.name}"?\n\n${detail}`)) {
      return;
    }
    try {
      await api(`${endpointFor(kind)}/${artifact.id}`, { method: "DELETE" });
      if (kind === "kernel") {
        publishKernels(kernels.filter((item) => item.id !== artifact.id));
        setKernelError("");
      } else {
        publishInitramfs(initramfs.filter((item) => item.id !== artifact.id));
        setInitramfsError("");
      }
      showToast(`Deleted ${noun} ${artifact.name}`);
    } catch (err) {
      const message = `Could not delete ${artifact.name}: ${
        err instanceof Error ? err.message : String(err)
      }`;
      if (kind === "kernel") {
        setKernelError(message);
      } else {
        setInitramfsError(message);
      }
    }
  };

  const startLightVM = async (vm: LightVM) => {
    const action = `start:${vm.id}`;
    setLightVMAction(action);
    setLightVMError("");
    try {
      const updated = await api<LightVM>(`/api/lightvm/instances/${vm.id}/start`, {
        method: "POST",
      });
      publishLightVMs(lightvms.map((item) => (item.id === updated.id ? updated : item)));
      showToast(`Started LightVM ${updated.name}`);
    } catch (err) {
      setLightVMError(
        `Could not start ${vm.name}: ${err instanceof Error ? err.message : String(err)}`
      );
      void loadLightVMs(false);
    } finally {
      setLightVMAction("");
    }
  };

  const stopLightVM = async (vm: LightVM) => {
    const action = `stop:${vm.id}`;
    setLightVMAction(action);
    setLightVMError("");
    try {
      const updated = await api<LightVM>(`/api/lightvm/instances/${vm.id}/stop`, {
        method: "POST",
      });
      if (updated.ephemeral && updated.status === "terminated") {
        publishLightVMs(lightvms.filter((item) => item.id !== updated.id));
        void loadInterfaces();
        void loadDisks();
        showToast(`Terminated ephemeral LightVM ${updated.name}`);
      } else {
        publishLightVMs(lightvms.map((item) => (item.id === updated.id ? updated : item)));
        showToast(`Stopped LightVM ${updated.name}`);
      }
    } catch (err) {
      setLightVMError(
        `Could not stop ${vm.name}: ${err instanceof Error ? err.message : String(err)}`
      );
      void loadLightVMs(false);
    } finally {
      setLightVMAction("");
    }
  };

  const openLightVMConsole = (vm: LightVM) => {
    if (!vm.console_enabled) {
      showToast("Console access is disabled. Edit the LightVM to enable it.", true);
      return;
    }
    if (vm.status !== "running") {
      showToast("Start the LightVM before opening its console.", true);
      return;
    }
    window.open(
      `/lightvm-console.html?vm=${encodeURIComponent(vm.id)}`,
      "_blank",
      "noopener"
    );
  };

  const removeLightVM = async (vm: LightVM) => {    if (
      !window.confirm(
        `Delete LightVM "${vm.name}"?\n\nThe definition is removed and its network interfaces are released. No workload is running.`
      )
    ) {
      return;
    }
    try {
      await api(`/api/lightvm/instances/${vm.id}`, { method: "DELETE" });
      publishLightVMs(lightvms.filter((item) => item.id !== vm.id));
      void loadInterfaces();
      setLightVMError("");
      showToast(`Deleted LightVM ${vm.name}`);
    } catch (err) {
      setLightVMError(
        `Could not delete ${vm.name}: ${err instanceof Error ? err.message : String(err)}`
      );
    }
  };

  const kernelSummary =
    kernels.length === 0
      ? loading
        ? "Loading kernels…"
        : "No LightVM kernels uploaded"
      : `${kernels.length} kernel${kernels.length === 1 ? "" : "s"}`;

  const initramfsSummary =
    initramfs.length === 0
      ? loading
        ? "Loading initramfs images…"
        : "No LightVM initramfs uploaded"
      : `${initramfs.length} initramfs image${initramfs.length === 1 ? "" : "s"}`;

  const filteringLightVMs = lightVMFilter.trim() !== "";
  const filteredLightVMs = lightvms.filter((vm) =>
    matchesWorkloadQuery(lightVMFilter, {
      name: vm.name,
      description: vm.description,
      labels: lightVMLabels.labels[vm.id],
    })
  );
  const lightVMSummary =
    lightvms.length === 0
      ? loading
        ? "Loading LightVMs…"
        : "No LightVMs defined"
      : filteringLightVMs
        ? `Showing ${filteredLightVMs.length} of ${lightvms.length} LightVM${
            lightvms.length === 1 ? "" : "s"
          } · ${filteredLightVMs.filter((vm) => vm.status === "running").length} running`
        : `${lightvms.length} LightVM${lightvms.length === 1 ? "" : "s"} · ${
            lightvms.filter((vm) => vm.status === "running").length
          } running`;
  const runtimeReady = runtimeStatus?.ready !== false;
  const selectedLightVMs = lightvms.filter((vm) => selectedIds.has(vm.id));
  const startableSelected = selectedLightVMs.filter(
    (vm) =>
      !isLightVMRunning(vm) &&
      (runtimeReady || !lightVMNeedsRuntimeTools(vm))
  );
  const runningSelected = selectedLightVMs.filter(isLightVMRunning);
  const restartableSelected = selectedLightVMs.filter(
    (vm) => vm.status === "running" && !vm.ephemeral
  );
  const allFilteredSelected =
    filteredLightVMs.length > 0 &&
    filteredLightVMs.every((vm) => selectedIds.has(vm.id));
  const someFilteredSelected = filteredLightVMs.some((vm) => selectedIds.has(vm.id));

  const toggleLightVMSelection = (id: string, checked: boolean) => {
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

  const toggleFilteredLightVMs = (checked: boolean) => {
    setSelectedIds((current) => {
      const next = new Set(current);
      for (const vm of filteredLightVMs) {
        if (checked) {
          next.add(vm.id);
        } else {
          next.delete(vm.id);
        }
      }
      return next;
    });
  };

  const runBulkLightVMOperation = async (
    action: "start" | "stop" | "restart",
    targets: LightVM[]
  ) => {
    if (targets.length === 0 || bulkBusy) {
      return;
    }
    const verbs = {
      start: { present: "start", past: "Started" },
      stop: { present: "stop", past: "Stopped" },
      restart: { present: "restart", past: "Restarted" },
    } as const;
    const verb = verbs[action];
    setBulkBusy(true);
    setLightVMError("");
    try {
      const results = await Promise.allSettled(
        targets.map(async (vm) => {
          if (action === "restart") {
            await api<LightVM>(`/api/lightvm/instances/${vm.id}/stop`, {
              method: "POST",
            });
            return api<LightVM>(`/api/lightvm/instances/${vm.id}/start`, {
              method: "POST",
            });
          }
          return api<LightVM>(`/api/lightvm/instances/${vm.id}/${action}`, {
            method: "POST",
          });
        })
      );
      const updated = new Map<string, LightVM>();
      const removed = new Set<string>();
      const failures: unknown[] = [];
      results.forEach((result) => {
        if (result.status === "fulfilled") {
          const item = result.value;
          if (item.ephemeral && item.status === "terminated") {
            removed.add(item.id);
          } else {
            updated.set(item.id, item);
          }
        } else {
          failures.push(result.reason);
        }
      });
      if (updated.size > 0 || removed.size > 0) {
        const next: LightVM[] = [];
        for (const vm of lightvms) {
          if (removed.has(vm.id)) {
            continue;
          }
          next.push(updated.get(vm.id) ?? vm);
        }
        publishLightVMs(sortArtifacts(next));
        if (removed.size > 0) {
          setSelectedIds((current) => {
            const nextSelected = new Set(current);
            for (const id of removed) {
              nextSelected.delete(id);
            }
            return nextSelected;
          });
        }
      }
      await Promise.allSettled([loadLightVMs(false), loadInterfaces(), loadDisks()]);
      if (failures.length > 0) {
        const detail = failures[0] instanceof Error ? failures[0].message : String(failures[0]);
        setLightVMError(
          `Could not ${verb.present} ${failures.length} of ${targets.length} LightVM${
            targets.length === 1 ? "" : "s"
          }: ${detail}`
        );
      }
      const messages: string[] = [];
      if (updated.size > 0) {
        messages.push(
          `${verb.past} ${updated.size} LightVM${updated.size === 1 ? "" : "s"}`
        );
      }
      if (removed.size > 0) {
        messages.push(
          `Terminated ${removed.size} ephemeral LightVM${removed.size === 1 ? "" : "s"}`
        );
      }
      if (messages.length > 0) {
        showToast(messages.join(" · "));
      }
    } finally {
      setBulkBusy(false);
    }
  };

  const deleteSelectedLightVMs = async () => {
    const targets = selectedLightVMs;
    if (targets.length === 0 || bulkBusy) {
      return;
    }
    const label = `${targets.length} LightVM${targets.length === 1 ? "" : "s"}`;
    if (
      !window.confirm(
        `Delete ${label}?\n\nThe definitions are removed and their network interfaces are released.`
      )
    ) {
      return;
    }
    setBulkBusy(true);
    setLightVMError("");
    try {
      const results = await Promise.allSettled(
        targets.map((vm) => api(`/api/lightvm/instances/${vm.id}`, { method: "DELETE" }))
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
        publishLightVMs(lightvms.filter((vm) => !deleted.has(vm.id)));
      }
      setSelectedIds(failed);
      await Promise.allSettled([loadLightVMs(false), loadInterfaces(), loadDisks()]);
      if (failed.size > 0) {
        const detail =
          firstFailure instanceof Error ? firstFailure.message : String(firstFailure);
        setLightVMError(
          `Could not delete ${failed.size} of ${targets.length} LightVM${
            targets.length === 1 ? "" : "s"
          }: ${detail}`
        );
      }
      if (deleted.size > 0) {
        showToast(
          `Deleted ${deleted.size} LightVM${deleted.size === 1 ? "" : "s"}`
        );
      }
    } finally {
      setBulkBusy(false);
    }
  };

  return (
    <>
      {runtimeStatus && !runtimeStatus.ready ? (
        <div class="banner" role="alert">
          <strong>LightVM runtime unavailable.</strong>{" "}
          {runtimeStatus.detail ||
            "Install buildah and virtiofsd before starting a container-image LightVM."}{" "}
          Disk-backed LightVMs without host-directory shares can still start.
        </div>
      ) : null}

      <div class="subtabs" role="tablist" aria-label="LightVM sections">
        {SECTIONS.map((item) => (
          <button
            key={item.id}
            class="subtab"
            type="button"
            role="tab"
            aria-selected={section === item.id}
            onClick={() => navigate(`/lightvm/${item.id}`)}
          >
            {item.label}
          </button>
        ))}
      </div>

      <section class="panel" aria-labelledby="kernels-heading" hidden={section !== "kernels"}>
        <div class="panel-head">
          <div>
            <h2 id="kernels-heading">LightVM kernels</h2>
            <p class="panel-subtitle">{kernelSummary}</p>
          </div>
          <div class="actions">
            <button class="button ghost" type="button" disabled={loading} onClick={() => void refresh()}>
              {loading ? "Refreshing…" : "Refresh"}
            </button>
            <button
              class="button primary"
              type="button"
              onClick={() => navigate("/lightvm/kernels/new")}
            >
              <span class="button-plus" aria-hidden="true">+</span>
              Add kernel
            </button>
          </div>
        </div>

        <p class="field-hint">
          Kernel images are uploaded to the host and paired with an initramfs when a LightVM is
          created. Names are unique; labels are managed by the shared label editor.
        </p>

        {kernelError ? (
          <div class="banner" role="alert">
            {kernelError}
          </div>
        ) : null}

        <div class="table-wrap">
          {kernels.length > 0 ? (
            <table>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">File</th>
                  <th scope="col">Size</th>
                  <th scope="col">Source</th>
                  <th scope="col" class="hide-sm">Updated</th>
                  <th scope="col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {kernels.map((kernel) => (
                  <tr key={kernel.id}>
                    <td>
                      <span class="vm-name">{kernel.name}</span>
                      {kernel.description ? (
                        <span class="vm-description" title={kernel.description}>
                          {kernel.description}
                        </span>
                      ) : null}
                      <EntityLabels
                        entityType="lightvm_kernel"
                        entityID={kernel.id}
                        name={kernel.name}
                        labels={kernelLabels.labels[String(kernel.id)]}
                        onSaved={(labels) =>
                          kernelLabels.setEntityLabels(String(kernel.id), labels)
                        }
                      />
                    </td>
                    <td>
                      <span class="vm-name mono">{kernel.file_name || "—"}</span>
                      <span class="vm-description mono" title={kernel.path}>
                        {kernel.path}
                      </span>
                    </td>
                    <td class="mono">{formatBytes(kernel.size_bytes)}</td>
                    <td class="mono">{kernel.managed ? "uploaded" : "host path"}</td>
                    <td class="updated hide-sm">{formatDate(kernel.updated_at)}</td>
                    <td>
                      <div class="actions">
                        <button
                          class="row-action"
                          type="button"
                          onClick={() => navigate(`/lightvm/kernels/${kernel.id}/edit`)}
                        >
                          Edit
                        </button>
                        <button
                          class="row-action danger"
                          type="button"
                          onClick={() => void removeArtifact("kernel", kernel)}
                        >
                          Delete
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <div class="empty">
              <div class="empty-mark" aria-hidden="true">
                ⌁
              </div>
              <h3>No LightVM kernels yet</h3>
              <p>Upload a kernel image to use as the boot kernel for LightVM instances.</p>
              <button
                class="button primary"
                type="button"
                onClick={() => navigate("/lightvm/kernels/new")}
              >
                Add kernel
              </button>
            </div>
          )}
        </div>
      </section>

      <section class="panel panel-spaced" aria-labelledby="initramfs-heading" hidden={section !== "initramfs"}>
        <div class="panel-head">
          <div>
            <h2 id="initramfs-heading">LightVM initramfs</h2>
            <p class="panel-subtitle">{initramfsSummary}</p>
          </div>
          <div class="actions">
            <button class="button ghost" type="button" disabled={loading} onClick={() => void refresh()}>
              {loading ? "Refreshing…" : "Refresh"}
            </button>
            <button
              class="button primary"
              type="button"
              onClick={() => navigate("/lightvm/initramfs/new")}
            >
              <span class="button-plus" aria-hidden="true">+</span>
              Add initramfs
            </button>
          </div>
        </div>

        <p class="field-hint">
          Initramfs images are uploaded to the host and paired with a kernel when a LightVM is
          created. Names are unique; labels are managed by the shared label editor.
        </p>

        {initramfsError ? (
          <div class="banner" role="alert">
            {initramfsError}
          </div>
        ) : null}

        <div class="table-wrap">
          {initramfs.length > 0 ? (
            <table>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">File</th>
                  <th scope="col">Size</th>
                  <th scope="col">Source</th>
                  <th scope="col" class="hide-sm">Updated</th>
                  <th scope="col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {initramfs.map((image) => (
                  <tr key={image.id}>
                    <td>
                      <span class="vm-name">{image.name}</span>
                      {image.description ? (
                        <span class="vm-description" title={image.description}>
                          {image.description}
                        </span>
                      ) : null}
                      <EntityLabels
                        entityType="lightvm_initramfs"
                        entityID={image.id}
                        name={image.name}
                        labels={initramfsLabels.labels[String(image.id)]}
                        onSaved={(labels) =>
                          initramfsLabels.setEntityLabels(String(image.id), labels)
                        }
                      />
                    </td>
                    <td>
                      <span class="vm-name mono">{image.file_name || "—"}</span>
                      <span class="vm-description mono" title={image.path}>
                        {image.path}
                      </span>
                    </td>
                    <td class="mono">{formatBytes(image.size_bytes)}</td>
                    <td class="mono">{image.managed ? "uploaded" : "host path"}</td>
                    <td class="updated hide-sm">{formatDate(image.updated_at)}</td>
                    <td>
                      <div class="actions">
                        <button
                          class="row-action"
                          type="button"
                          onClick={() => navigate(`/lightvm/initramfs/${image.id}/edit`)}
                        >
                          Edit
                        </button>
                        <button
                          class="row-action danger"
                          type="button"
                          onClick={() => void removeArtifact("initramfs", image)}
                        >
                          Delete
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <div class="empty">
              <div class="empty-mark" aria-hidden="true">
                ◌
              </div>
              <h3>No LightVM initramfs yet</h3>
              <p>Upload an initramfs image to pair with a kernel for LightVM instances.</p>
              <button
                class="button primary"
                type="button"
                onClick={() => navigate("/lightvm/initramfs/new")}
              >
                Add initramfs
              </button>
            </div>
          )}
        </div>
      </section>

      <section class="panel panel-spaced" aria-labelledby="lightvms-heading" hidden={section !== "instances"}>
        <div class="panel-head">
          <div>
            <h2 id="lightvms-heading">LightVMs</h2>
            <p class="panel-subtitle">{lightVMSummary}</p>
          </div>
          <div class="actions list-controls">
            <input
              class="filter-input"
              type="search"
              aria-label="Filter LightVMs by name or label"
              placeholder="Filter by name or label…"
              value={lightVMFilter}
              disabled={lightvms.length === 0}
              onInput={(event) => setLightVMFilter(event.currentTarget.value)}
            />
            <ColumnPicker
              options={LIGHTVM_COLUMNS}
              visible={visibleColumns}
              onToggle={toggleColumn}
              onReset={resetColumns}
            />
            <button class="button ghost" type="button" disabled={loading} onClick={() => void refresh()}>
              {loading ? "Refreshing…" : "Refresh"}
            </button>
            <button
              class="button primary"
              type="button"
              disabled={kernels.length === 0 || initramfs.length === 0}
              title={
                kernels.length === 0
                  ? "Upload a kernel first."
                  : initramfs.length === 0
                    ? "Upload an initramfs first."
                    : ""
              }
              onClick={() => navigate("/lightvm/instances/new")}
            >
              <span class="button-plus" aria-hidden="true">+</span>
              Add LightVM
            </button>
          </div>
        </div>

        <p class="field-hint">
          A LightVM combines uploaded kernel and initramfs images with an optional container
          image or attached disks. Container-image LightVMs receive environment and startup
          files in their mounted rootfs; disk-backed LightVMs receive them, plus any
          user-supplied config files, on a read-only rookery-config virtio-blk device,
          which the bundled disk-root and overlay-root initramfs images extract into
          /run/rookery and run as PID 1. Mark a definition ephemeral to terminate its
          QEMU, virtiofsd, and attempt container automatically when the guest exits,
          delete the definition, and release its disks and network interfaces for
          other workloads (the disk and network records themselves remain).
        </p>

        {lightVMError ? (
          <div class="banner" role="alert">
            {lightVMError}
          </div>
        ) : null}

        <BulkActionBar
          selectedCount={selectedLightVMs.length}
          busy={bulkBusy}
          onClear={() => setSelectedIds(new Set())}
        >
          <button
            class="button ghost"
            type="button"
            disabled={bulkBusy || startableSelected.length === 0}
            title={
              startableSelected.length === 0
                ? "No selected LightVMs can be started."
                : ""
            }
            onClick={() => void runBulkLightVMOperation("start", startableSelected)}
          >
            Start{startableSelected.length > 0 ? ` (${startableSelected.length})` : ""}
          </button>
          <button
            class="button ghost"
            type="button"
            disabled={bulkBusy || runningSelected.length === 0}
            title={
              runningSelected.length === 0 ? "No selected LightVMs are running." : ""
            }
            onClick={() => void runBulkLightVMOperation("stop", runningSelected)}
          >
            Stop{runningSelected.length > 0 ? ` (${runningSelected.length})` : ""}
          </button>
          <button
            class="button ghost"
            type="button"
            disabled={bulkBusy || restartableSelected.length === 0}
            title={
              restartableSelected.length === 0
                ? "No selected LightVMs are running to restart."
                : ""
            }
            onClick={() => void runBulkLightVMOperation("restart", restartableSelected)}
          >
            Restart{restartableSelected.length > 0 ? ` (${restartableSelected.length})` : ""}
          </button>
          <button
            class="button ghost danger"
            type="button"
            disabled={bulkBusy}
            onClick={() => void deleteSelectedLightVMs()}
          >
            Delete ({selectedLightVMs.length})
          </button>
        </BulkActionBar>

        {lightvms.length > 0 && filteredLightVMs.length > 0 ? (
          <div class="mobile-select-bar">
            <label class="checkbox-row">
              <SelectAllCheckbox
                checked={allFilteredSelected}
                indeterminate={someFilteredSelected && !allFilteredSelected}
                disabled={filteredLightVMs.length === 0}
                label="Select all visible LightVMs"
                onChange={toggleFilteredLightVMs}
              />
              <span>Select all visible ({filteredLightVMs.length})</span>
            </label>
          </div>
        ) : null}

        <div class="table-wrap">
          {lightvms.length > 0 && filteredLightVMs.length === 0 ? (
            <div class="empty">
              <div class="empty-mark" aria-hidden="true">
                ⌕
              </div>
              <h3>No matching LightVMs</h3>
              <p>No LightVM names, descriptions, or labels match “{lightVMFilter.trim()}”.</p>
              <button class="button ghost" type="button" onClick={() => setLightVMFilter("")}>
                Clear filter
              </button>
            </div>
          ) : lightvms.length > 0 ? (
            <table class="responsive-table">
              <thead>
                <tr>
                  <th scope="col" class="selection-col">
                    <SelectAllCheckbox
                      checked={allFilteredSelected}
                      indeterminate={someFilteredSelected && !allFilteredSelected}
                      disabled={filteredLightVMs.length === 0}
                      label="Select all visible LightVMs"
                      onChange={toggleFilteredLightVMs}
                    />
                  </th>
                  <th scope="col">Name</th>
                  {visibleColumns.has("status") ? <th scope="col">Status</th> : null}
                  {visibleColumns.has("resources") ? <th scope="col">Resources</th> : null}
                  {visibleColumns.has("boot") ? <th scope="col">Boot images</th> : null}
                  {visibleColumns.has("image") ? <th scope="col">Container image</th> : null}
                  {visibleColumns.has("workload") ? <th scope="col">Workload</th> : null}
                  {visibleColumns.has("interfaces") ? <th scope="col">Interfaces</th> : null}
                  {visibleColumns.has("updated") ? (
                    <th scope="col" class="hide-sm">Updated</th>
                  ) : null}
                  <th scope="col" class="row-actions-col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {filteredLightVMs.map((vm) => {
                  const args = Array.isArray(vm.executable_args) ? vm.executable_args : [];
                  const env = Array.isArray(vm.env) ? vm.env : [];
                  const configFiles = Array.isArray(vm.config_files) ? vm.config_files : [];
                  const attached = Array.isArray(vm.interfaces) ? vm.interfaces : [];
                  const consoles = Array.isArray(vm.consoles) ? vm.consoles : [];
                  const paused = Boolean(vm.run_state?.startsWith("paused"));
                  const running = isLightVMRunning(vm);
                  const starting = lightVMAction === `start:${vm.id}`;
                  const stopping = lightVMAction === `stop:${vm.id}`;
                  const runtimeBlocked = !runtimeReady && lightVMNeedsRuntimeTools(vm);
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
                            toggleLightVMSelection(vm.id, event.currentTarget.checked)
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
                        {vm.ephemeral ? (
                          <span
                            class="vm-description mono"
                            title="When the guest exits, Rookery tears down QEMU, virtiofsd, and the attempt container, deletes this definition, and releases its disk/interface attachments."
                          >
                            ephemeral · one-shot
                          </span>
                        ) : null}
                        <EntityLabels
                          entityType="lightvm"
                          entityID={vm.id}
                          name={vm.name}
                          labels={lightVMLabels.labels[vm.id]}
                          onSaved={(labels) => lightVMLabels.setEntityLabels(vm.id, labels)}
                        />
                      </td>
                      {visibleColumns.has("status") ? (
                        <td class="cell-status">
                          <span class="status-badge" data-status={paused ? "paused" : vm.status}>
                            {paused ? vm.run_state : vm.status || "unknown"}
                          </span>
                          {vm.console_socket ? (
                            <span class="vm-description mono" title={vm.console_socket}>
                              {vm.console_socket}
                            </span>
                          ) : null}
                        </td>
                      ) : null}
                      {visibleColumns.has("resources") ? (
                        <td class="mono" data-label="Resources">
                          <span>{vm.vcpus} vCPU · {vm.memory_mb} MB</span>
                          {vm.console_enabled ? <span class="vm-description">console enabled</span> : null}
                          <span class="vm-description">
                            {consoles.length} console{consoles.length === 1 ? "" : "s"}
                          </span>
                          {vm.cgroup_class ? (
                            <span class="vm-description">cgroup {vm.cgroup_class}</span>
                          ) : null}
                        </td>
                      ) : null}
                      {visibleColumns.has("boot") ? (
                        <td data-label="Boot images">
                          <span class="vm-name">{vm.kernel_name || "—"}</span>
                          <span class="vm-description">{vm.initramfs_name || "—"}</span>
                          <span class="vm-description mono" title={vm.append}>
                            {vm.append ? `append: ${vm.append}` : "append: none"}
                          </span>
                        </td>
                      ) : null}
                      {visibleColumns.has("image") ? (
                        <td class="mono" data-label="Container image">{vm.image || "disk boot"}</td>
                      ) : null}
                      {visibleColumns.has("workload") ? (
                        <td data-label="Workload">
                          <span
                            class="vm-name mono"
                            title={vm.executable_script || vm.executable_path || ""}
                          >
                            {vm.executable_script ? "inline script" : vm.executable_path || "—"}
                          </span>
                          <span class="vm-description mono" title={args.join(" ")}>
                            {vm.executable_script
                              ? vm.image
                                ? "contents written to /.entrypoint"
                                : "startup-cmd in rookery-config"
                              : args.length
                                ? args.join(" ")
                                : "no arguments"}
                          </span>
                          <span class="vm-description">
                            {env.length} env var{env.length === 1 ? "" : "s"}
                            {configFiles.length > 0
                              ? ` · ${configFiles.length} config file${configFiles.length === 1 ? "" : "s"}`
                              : ""}
                            {!vm.image && (env.length > 0 || configFiles.length > 0 || vm.executable_path || vm.executable_script)
                              ? " · rookery-config"
                              : ""}
                          </span>
                        </td>
                      ) : null}
                      {visibleColumns.has("interfaces") ? (
                        <td
                          class={attached.length ? "mono" : "mono muted"}
                          data-label="Interfaces"
                          title={attached.map((item) => item.name).join(", ")}
                        >
                          {attached.length ? attached.map((item) => item.name).join(", ") : "none"}
                        </td>
                      ) : null}
                      {visibleColumns.has("updated") ? (
                        <td class="updated hide-sm" data-label="Updated">{formatDate(vm.updated_at)}</td>
                      ) : null}
                      <td class="row-actions-col">
                        <div class="actions">
                          {running ? (
                            <button
                              class="row-action"
                              type="button"
                              disabled={stopping}
                              onClick={() => void stopLightVM(vm)}
                            >
                              {stopping ? "Stopping…" : "Stop"}
                            </button>
                          ) : (
                            <button
                              class="row-action"
                              type="button"
                              disabled={starting || runtimeBlocked}
                              title={
                                runtimeBlocked
                                  ? runtimeStatus?.detail ||
                                    "Install buildah and virtiofsd before starting this LightVM."
                                  : ""
                              }
                              onClick={() => void startLightVM(vm)}
                            >
                              {starting ? "Starting…" : "Start"}
                            </button>
                          )}
                          <button
                            class="row-action"
                            type="button"
                            disabled={!vm.console_enabled || vm.status !== "running"}
                            title={
                              !vm.console_enabled
                                ? "Console access is disabled. Edit the LightVM to enable it."
                                : vm.status !== "running"
                                  ? "Start the LightVM before opening its console."
                                  : ""
                            }
                            onClick={() => openLightVMConsole(vm)}
                          >
                            Console
                          </button>
                          <button
                            class="row-action"
                            type="button"
                            onClick={() => navigate(`/lightvm/instances/${vm.id}/monitor`)}
                          >
                            Monitor
                          </button>
                          {running ? (
                            <button
                              class="row-action"
                              type="button"
                              title="View this running LightVM's configuration without editing it."
                              onClick={() => navigate(`/lightvm/instances/${vm.id}/details`)}
                            >
                              Details
                            </button>
                          ) : (
                            <button
                              class="row-action"
                              type="button"
                              onClick={() => navigate(`/lightvm/instances/${vm.id}/edit`)}
                            >
                              Edit
                            </button>
                          )}
                          <button
                            class="row-action danger"
                            type="button"
                            onClick={() => void removeLightVM(vm)}
                          >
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
                ▢
              </div>
              <h3>No LightVMs yet</h3>
              <p>
                Upload a kernel and initramfs, then define a container-image or disk-backed LightVM.
              </p>
              <button
                class="button primary"
                type="button"
                disabled={kernels.length === 0 || initramfs.length === 0}
                title={
                  kernels.length === 0
                    ? "Upload a kernel first."
                    : initramfs.length === 0
                      ? "Upload an initramfs first."
                      : ""
                }
                onClick={() => navigate("/lightvm/instances/new")}
              >
                Add LightVM
              </button>
            </div>
          )}
        </div>
      </section>

      <div hidden={section !== "templates"}>
        <TemplatesTab kernels={kernels} initramfs={initramfs} />
      </div>

      <div hidden={section !== "groups"}>
        <GroupsTab />
      </div>

      {dialog ? (
        <ArtifactDialog
          key={`${dialog.kind}-${dialog.artifact ? dialog.artifact.id : "new"}`}
          kind={dialog.kind}
          artifact={dialog.artifact}
          onClose={() => {
            setDialog(null);
            navigate(`/lightvm/${sectionFor(dialog.kind)}`, true);
          }}
          onSaved={(saved, created) => {
            const kind = dialog.kind;
            setDialog(null);
            navigate(`/lightvm/${sectionFor(kind)}`, true);
            if (kind === "kernel") {
              const kernel = saved as LightVMKernel;
              publishKernels(
                created
                  ? sortArtifacts([...kernels, kernel])
                  : sortArtifacts(
                      kernels.map((item) => (item.id === kernel.id ? kernel : item))
                    )
              );
              setKernelError("");
            } else {
              const image = saved as LightVMInitramfs;
              publishInitramfs(
                created
                  ? sortArtifacts([...initramfs, image])
                  : sortArtifacts(
                      initramfs.map((item) => (item.id === image.id ? image : item))
                    )
              );
              setInitramfsError("");
            }
            const noun = kind === "kernel" ? "kernel" : "initramfs";
            showToast(created ? `Added ${noun} ${saved.name}` : `Saved ${noun} ${saved.name}`);
          }}
        />
      ) : null}

      {lightVMDialog ? (
        <LightVMDialog
          key={
            lightVMDialog.vm
              ? `${lightVMDialog.readOnly ? "details" : "edit"}-${lightVMDialog.vm.id}`
              : "new"
          }
          vm={lightVMDialog.vm}
          kernels={kernels}
          initramfs={initramfs}
          interfaces={interfaces}
          disks={disks}
          readOnly={lightVMDialog.readOnly}
          onClose={() => {
            setLightVMDialog(null);
            navigate("/lightvm/instances", true);
          }}
          onSaved={(saved) => {
            const created = lightVMDialog.vm === null;
            setLightVMDialog(null);
            navigate("/lightvm/instances", true);
            publishLightVMs(
              created
                ? sortArtifacts([...lightvms, saved])
                : sortArtifacts(lightvms.map((item) => (item.id === saved.id ? saved : item)))
            );
            setLightVMError("");
            void loadInterfaces();
            showToast(created ? `Created LightVM ${saved.name}` : `Saved LightVM ${saved.name}`);
          }}
        />
      ) : null}

      {monitorVM ? (
        <WorkloadMonitorDialog
          key={`monitor-${monitorVM.id}`}
          kind="LightVM"
          id={monitorVM.id}
          name={monitorVM.name}
          memoryMB={monitorVM.memory_mb}
          onClose={() => {
            setMonitorVM(null);
            navigate("/lightvm/instances", true);
          }}
        />
      ) : null}
    </>
  );
}
