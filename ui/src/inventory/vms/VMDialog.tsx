import { useEffect, useRef, useState } from "preact/hooks";
import { api } from "../../shared/api";
import { LabelsInput, saveEntityLabelsWithToast, useEntityLabelDraft } from "../../shared/labels";
import { formatByteSize } from "../../shared/format";
import type {
  CgroupSettings,
  Disk,
  Media,
  VM,
  VMDisk,
  VirtualInterface,
  VMInterface,
} from "../types";
import { diskNeedsThinPool } from "./disk-predicates";

type VMDialogProps = {
  vm: VM | null;
  disks: Disk[];
  media: Media[];
  interfaces: VirtualInterface[];
  thinPoolReady: boolean;
  vppReady: boolean;
  readOnly?: boolean;
  onClose: () => void;
  onSaved: (vm: VM) => void;
};

const NAME_PATTERN = "[A-Za-z0-9][A-Za-z0-9._\\-]*";

/**
 * vmDisks returns a VM's disks array, falling back to the legacy single disk field; a null VM
 * or one with neither yields an empty array.
 */
function vmDisks(vm: VM | null): VMDisk[] {
  if (!vm) {
    return [];
  }
  if (Array.isArray(vm.disks) && vm.disks.length > 0) {
    return vm.disks;
  }
  if (vm.disk) {
    return [vm.disk];
  }
  if (vm.disk_id !== undefined) {
    return [];
  }
  return [];
}

/**
 * vmInterfaces returns the VM's network interfaces, or an empty array when the VM is null or
 * has none.
 */
function vmInterfaces(vm: VM | null): VMInterface[] {
  return Array.isArray(vm?.interfaces) ? vm.interfaces : [];
}

/**
 * diskSerialPayload builds a map from disk ID to trimmed serial for every disk that has a
 * non-empty serial.
 */
function diskSerialPayload(disks: VMDisk[]): Record<string, string> {
  const serials: Record<string, string> = {};
  for (const disk of disks) {
    const serial = (disk.serial ?? "").trim();
    if (serial) {
      serials[String(disk.id)] = serial;
    }
  }
  return serials;
}

/**
 * VMDialog renders the create/edit VM modal with name, description, vCPU and memory sizing,
 * console access, cgroup class, boot media, disks with serials, interfaces, and labels. It
 * validates unique serials and creation readiness (VPP and thin pool), blocks disk and interface
 * changes while the VM runs, then POSTs or PUTs the VM and saves its labels.
 */
export function VMDialog({
  vm,
  disks,
  media,
  interfaces,
  thinPoolReady,
  vppReady,
  readOnly = false,
  onClose,
  onSaved,
}: VMDialogProps) {
  const editing = vm !== null;
  const [name, setName] = useState(vm?.name ?? "");
  const [description, setDescription] = useState(vm?.description ?? "");
  const status = vm?.status ?? "stopped";
  const [vcpus, setVCPUs] = useState(String(vm?.vcpus ?? 1));
  const [memoryMB, setMemoryMB] = useState(String(vm?.memory_mb ?? 512));
  const [consoleEnabled, setConsoleEnabled] = useState(Boolean(vm?.console_enabled));
  const [cgroupSettings, setCgroupSettings] = useState<CgroupSettings | null>(null);
  const [cgroupClass, setCgroupClass] = useState(vm?.cgroup_class || "");
  const [labels, setLabels] = useEntityLabelDraft("vm", vm?.id);
  const [bootMediaID, setBootMediaID] = useState(
    vm?.boot_media_id !== undefined ? String(vm.boot_media_id) : ""
  );
  const [selectedDisks, setSelectedDisks] = useState<VMDisk[]>(() => vmDisks(vm));
  const [selectedInterfaces, setSelectedInterfaces] = useState<VMInterface[]>(() => vmInterfaces(vm));
  const [diskChoice, setDiskChoice] = useState("");
  const [interfaceChoice, setInterfaceChoice] = useState("");
  const [diskHint, setDiskHint] = useState("");
  const [interfaceHint, setInterfaceHint] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const dialogRef = useRef<HTMLDialogElement | null>(null);
  const nameRef = useRef<HTMLInputElement | null>(null);
  const formRef = useRef<HTMLFormElement | null>(null);

  const running = Boolean(vm && (vm.status === "running" || vm.status === "starting"));
  const selectedDiskIDs = new Set(selectedDisks.map((disk) => disk.id));
  const selectedInterfaceIDs = new Set(selectedInterfaces.map((iface) => iface.id));
  const cgroupClasses = Array.isArray(cgroupSettings?.classes) ? cgroupSettings.classes : [];
  const leafCgroupClasses = cgroupClasses.filter(
    (item) => !cgroupClasses.some((other) => other.name.startsWith(item.name + "/"))
  );

  const availableDisks = disks.filter((disk) => {
    if (disk.is_template) {
      return false;
    }
    if (selectedDiskIDs.has(disk.id)) {
      return false;
    }
    if (disk.deletion_state) {
      return false;
    }
    if (disk.read_only) {
      // Read-only disks are shareable across VMs and LightVMs.
      return true;
    }
    if (disk.attached_lightvm_id) {
      return false;
    }
    return !disk.attached_vm_id || (vm !== null && disk.attached_vm_id === vm.id);
  });

  const availableInterfaces = interfaces.filter((iface) => {
    if (selectedInterfaceIDs.has(iface.id)) {
      return false;
    }
    return (
      (!iface.attached_vm_id && !iface.attached_lightvm_id) ||
      (vm !== null && iface.attached_vm_id === vm.id)
    );
  });

  useEffect(() => {
    dialogRef.current?.showModal();
    nameRef.current?.focus();
  }, []);

  useEffect(() => {
    api<CgroupSettings>("/api/cgroup-settings")
      .then(setCgroupSettings)
      .catch(() => setCgroupSettings(null));
  }, []);
  useEffect(() => {
    if (running) {
      setDiskHint("Stop the VM before changing its disks.");
    } else if (availableDisks.length === 0 && selectedDisks.length === 0) {
      setDiskHint("Create a disk on the Disks tab first.");
    } else {
      setDiskHint("Choose a disk and click Add. The first disk is the boot disk. Set an optional serial so the guest can identify each disk. Remove disks with the buttons below.");
    }
  }, [availableDisks.length, selectedDisks.length, running]);

  useEffect(() => {
    if (running) {
      setInterfaceHint("Stop the VM before changing network interfaces.");
    } else if (availableInterfaces.length === 0 && selectedInterfaces.length === 0) {
      setInterfaceHint("Create a Rookery Virtual Interface on the Network tab first.");
    } else {
      setInterfaceHint("Choose an interface and click Add. Remove interfaces with the buttons below.");
    }
  }, [availableInterfaces.length, selectedInterfaces.length, running]);

  const close = () => {
    if (!saving) {
      dialogRef.current?.close();
    }
  };

  const addDisk = () => {
    const id = Number(diskChoice);
    if (!id || running) {
      return;
    }
    const disk = disks.find((item) => item.id === id);
    const selected = disk ?? selectedDisks.find((item) => item.id === id);
    if (selected) {
      setSelectedDisks((current) => (current.some((item) => item.id === selected.id) ? current : [...current, selected]));
      setDiskChoice("");
    }
  };

  const removeDisk = (id: number) => {
    if (running) {
      return;
    }
    setSelectedDisks((current) => current.filter((disk) => disk.id !== id));
  };

  const setDiskSerial = (id: number, serial: string) => {
    setSelectedDisks((current) =>
      current.map((disk) => (disk.id === id ? { ...disk, serial } : disk))
    );
  };

  const addInterface = () => {
    const id = Number(interfaceChoice);
    if (!id || running) {
      return;
    }
    const iface =
      interfaces.find((item) => item.id === id) ||
      selectedInterfaces.find((item) => item.id === id);
    if (iface) {
      setSelectedInterfaces((current) =>
        current.some((item) => item.id === iface.id) ? current : [...current, iface]
      );
      setInterfaceChoice("");
    }
  };

  const removeInterface = (id: number) => {
    if (running) {
      return;
    }
    setSelectedInterfaces((current) => current.filter((iface) => iface.id !== id));
  };

  const submit = async (event: Event) => {
    event.preventDefault();
    if (readOnly || saving) {
      return;
    }
    if (!formRef.current?.reportValidity()) {
      return;
    }
    if (selectedDisks.length === 0) {
      setError("Select at least one disk.");
      return;
    }
    const serials = selectedDisks
      .map((disk) => (disk.serial ?? "").trim())
      .filter((serial) => serial.length > 0);
    if (new Set(serials).size !== serials.length) {
      setError("Disk serials must be unique within the VM.");
      return;
    }
    if (!editing) {
      const needsThinPool = selectedDisks.some((disk) => diskNeedsThinPool(disk));
      if (!vppReady) {
        setError("FD.io VPP is not ready. VM creation is blocked until VPP is reachable.");
        return;
      }
      if (needsThinPool && !thinPoolReady) {
        setError("The thin pool is not ready. Select a non-LVM disk or fix the thin pool first.");
        return;
      }
    }

    const payload: Record<string, unknown> = {
      name: name.trim(),
      description: description.trim(),
      vcpus: Number(vcpus),
      memory_mb: Number(memoryMB),
      console_enabled: consoleEnabled,
    };

    const diskSerials = diskSerialPayload(selectedDisks);
    if (!editing) {
      payload.disk_ids = selectedDisks.map((disk) => disk.id);
      if (Object.keys(diskSerials).length > 0) {
        payload.disk_serials = diskSerials;
      }
      if (selectedInterfaces.length > 0) {
        payload.interface_ids = selectedInterfaces.map((iface) => iface.id);
      }
    } else if (!running) {
      payload.disk_ids = selectedDisks.map((disk) => disk.id);
      payload.disk_serials = diskSerials;
      payload.interface_ids = selectedInterfaces.map((iface) => iface.id);
      // The gateway treats omitted repeated fields as unchanged; editing the
      // dialog is an explicit replacement, including an empty interface set.
      payload.replace_disk_ids = true;
      payload.replace_interface_ids = true;
    }

    const bootMedia = Number(bootMediaID);
    if (bootMedia) {
      payload.boot_media_id = bootMedia;
    }

    payload.cgroup_class = cgroupClass;

    setError("");
    setSaving(true);
    try {
      const saved = await api<VM>(editing ? `/api/vms/${vm?.id}` : "/api/vms", {
        method: editing ? "PUT" : "POST",
        body: JSON.stringify(payload),
      });
      await saveEntityLabelsWithToast("vm", saved.id, saved.name || name.trim(), labels);
      onSaved(saved);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  };

  return (
    <dialog
      ref={dialogRef}
      id="vm-dialog"
      aria-labelledby="dialog-title"
      onClose={onClose}
      onClick={(event) => {
        if (event.target === event.currentTarget) {
          close();
        }
      }}
      onCancel={(event) => {
        if (saving) {
          event.preventDefault();
        }
      }}
    >
      <form ref={formRef} novalidate onSubmit={(event) => void submit(event)}>
        <header class="dialog-head">
          <div>
            <p class="eyebrow">
              {readOnly ? "Instance details" : editing ? "Edit instance" : "New instance"}
            </p>
            <h2 id="dialog-title">
              {readOnly ? `${vm?.name} details` : editing ? `Edit ${vm?.name}` : "Create VM"}
            </h2>
          </div>
          <button class="icon-button" type="button" aria-label="Close dialog" onClick={close}>
            ×
          </button>
        </header>

        {readOnly ? (
          <p class="dialog-note">
            Read-only view of this instance's configuration. Close this view and use Edit
            to change settings allowed while the VM is running; disks and network
            interfaces can only be changed while the VM is stopped.
          </p>
        ) : null}

        <fieldset class="form-grid dialog-form-fieldset" disabled={readOnly}>
          <label class="field field-wide">
            <span class="field-label">Name</span>
            <input
              ref={nameRef}
              type="text"
              required
              maxlength={64}
              pattern={NAME_PATTERN}
              autocomplete="off"
              spellcheck={false}
              placeholder="web-01"
              value={name}
              onInput={(event) => setName(event.currentTarget.value)}
            />
            <span class="field-hint">Letters, digits, dots, dashes and underscores.</span>
          </label>

          <label class="field">
            <span class="field-label">Power</span>
            <input type="text" value={editing ? status : "Starts automatically"} disabled />
            <span class="field-hint">
              {editing
                ? "Managed by Start/Stop on the inventory table."
                : "New VMs start right away; use Stop on the inventory table to shut one down."}
            </span>
          </label>

          <label class="field">
            <span class="field-label">vCPUs</span>
            <input
              type="number"
              required
              min={1}
              max={128}
              step={1}
              value={vcpus}
              onInput={(event) => setVCPUs(event.currentTarget.value)}
            />
          </label>

          <label class="field">
            <span class="field-label">Memory (MB)</span>
            <input
              type="number"
              required
              min={128}
              max={1048576}
              step={128}
              value={memoryMB}
              onInput={(event) => setMemoryMB(event.currentTarget.value)}
            />
          </label>

          <div class="field field-wide">
            <span class="field-label">Disks</span>
            <div class="interface-picker">
              <select
                value={diskChoice}
                disabled={running || availableDisks.length === 0}
                onChange={(event) => setDiskChoice(event.currentTarget.value)}
              >
                <option value="">{availableDisks.length > 0 ? "Select a disk…" : "No disks available"}</option>
                {availableDisks.map((disk) => (
                  <option value={String(disk.id)} key={disk.id}>
                    {disk.name} · {formatByteSize(disk.size_bytes || disk.size_gb * 1024 ** 3)}
                    {disk.source === "host-device" ? " · passthrough" : disk.source === "kouja" ? " · kouja" : ""}
                    {disk.read_only ? " · read-only" : ""}
                  </option>
                ))}
              </select>
              <button
                class="button ghost"
                type="button"
                disabled={running || availableDisks.length === 0}
                onClick={addDisk}
              >
                Add
              </button>
            </div>
            <ul class="interface-list">
              {selectedDisks.length === 0 ? (
                <li class="empty">No disks selected</li>
              ) : (
                selectedDisks.map((disk, index) => (
                  <li key={disk.id}>
                    <span class="interface-list-name">
                      {disk.name}
                      <span class="interface-list-network">
                        {formatByteSize(disk.size_bytes || disk.size_gb * 1024 ** 3)}
                        {disk.source === "host-device" ? " · passthrough" : disk.source === "kouja" ? " · kouja" : ""}
                        {disk.read_only ? " · read-only" : ""}
                        {index === 0 ? " · boot" : ""}
                      </span>
                    </span>
                    <label class="disk-serial">
                      <span class="sr-only">Serial for {disk.name}</span>
                      <input
                        type="text"
                        maxlength={20}
                        pattern="[A-Za-z0-9._:-]*"
                        autocomplete="off"
                        spellcheck={false}
                        placeholder="serial (optional)"
                        title="Guest-visible virtio-blk serial, up to 20 bytes"
                        value={disk.serial ?? ""}
                        disabled={running}
                        onInput={(event) => setDiskSerial(disk.id, event.currentTarget.value)}
                      />
                    </label>
                    <button
                      class="row-action danger"
                      type="button"
                      disabled={running}
                      onClick={() => removeDisk(disk.id)}
                    >
                      Remove
                    </button>
                  </li>
                ))
              )}
            </ul>
            <span class="field-hint">{diskHint}</span>
          </div>

          <label class="field field-wide">
            <span class="field-label">Boot media <em>optional</em></span>
            <select value={bootMediaID} onChange={(event) => setBootMediaID(event.currentTarget.value)}>
              <option value="">Boot from disk</option>
              {media.map((item) => (
                <option value={String(item.id)} key={item.id}>
                  {item.name} · {formatByteSize(item.size_bytes)}
                </option>
              ))}
            </select>
            <span class="field-hint">Read-only ISO from the Installation media tab. You can change this later.</span>
          </label>

          <label class="field field-wide checkbox-field">
            <span class="field-label">Console access</span>
            <span class="checkbox-row">
              <input
                type="checkbox"
                checked={consoleEnabled}
                onChange={(event) => setConsoleEnabled(event.currentTarget.checked)}
              />
              <span>Allow end users to open this VM's console</span>
            </span>
            <span class="field-hint">When disabled, the console page and VNC WebSocket are blocked.</span>
          </label>

          <div class="field field-wide cgroup-vm-section">
            <label class="field">
              <span class="field-label">
                Cgroup class <em>optional</em>
              </span>
              <select value={cgroupClass} onChange={(event) => setCgroupClass(event.currentTarget.value)}>
                <option value="">Shared cgroup (host defaults)</option>
                {!leafCgroupClasses.some((item) => item.name === cgroupClass) && cgroupClass ? (
                  <option value={cgroupClass}>{cgroupClass} (not a leaf class)</option>
                ) : null}
                {leafCgroupClasses.map((item) => (
                  <option value={item.name} key={item.name}>
                    {item.name}
                  </option>
                ))}
              </select>
              <span class="field-hint">
                Select a class defined in Settings. Changes are applied immediately to a running VM
                by moving its QEMU process into the class cgroup.
                {cgroupSettings && !cgroupSettings.enabled
                  ? " Host-wide cgroup limits are disabled in Settings; the class applies when host cgroup limits are enabled."
                  : ""}
              </span>
            </label>
          </div>

          <div class="field field-wide">
            <span class="field-label">Network interfaces <em>optional</em></span>
            <div class="interface-picker">
              <select
                value={interfaceChoice}
                disabled={running || availableInterfaces.length === 0}
                onChange={(event) => setInterfaceChoice(event.currentTarget.value)}
              >
                <option value="">
                  {availableInterfaces.length > 0 ? "Select an interface…" : "No interfaces available"}
                </option>
                {availableInterfaces.map((iface) => (
                  <option value={String(iface.id)} key={iface.id}>
                    {iface.name} · {iface.network_name}
                  </option>
                ))}
              </select>
              <button
                class="button ghost"
                type="button"
                disabled={running || availableInterfaces.length === 0}
                onClick={addInterface}
              >
                Add
              </button>
            </div>
            <ul class="interface-list">
              {selectedInterfaces.length === 0 ? (
                <li class="empty">No interfaces selected</li>
              ) : (
                selectedInterfaces.map((iface) => (
                  <li key={iface.id}>
                    <span class="interface-list-name">
                      {iface.name}
                      <span class="interface-list-network">{iface.network_name}</span>
                    </span>
                    <button
                      class="row-action danger"
                      type="button"
                      disabled={running}
                      onClick={() => removeInterface(iface.id)}
                    >
                      Remove
                    </button>
                  </li>
                ))
              )}
            </ul>
            <span class="field-hint">{interfaceHint}</span>
          </div>

          <label class="field field-wide">
            <span class="field-label">Description <em>optional</em></span>
            <textarea
              rows={3}
              maxlength={2000}
              placeholder="What is this instance for?"
              value={description}
              onInput={(event) => setDescription(event.currentTarget.value)}
            />
          </label>

          <div class="field field-wide">
            <LabelsInput labels={labels} onChange={setLabels} disabled={saving} />
          </div>
        </fieldset>

        {error ? (
          <p class="form-error" role="alert">
            {error}
          </p>
        ) : null}

        <footer class="dialog-actions">
          <button class="button ghost" type="button" disabled={saving} onClick={close}>
            {readOnly ? "Close" : "Cancel"}
          </button>
          {readOnly ? (
            <button
              class="button primary"
              type="button"
              disabled
              title="This is a read-only view. Close it and use Edit to make changes."
            >
              Edit
            </button>
          ) : (
            <button class="button primary" type="submit" disabled={saving}>
              {saving ? (editing ? "Saving…" : "Creating…") : editing ? "Save changes" : "Create VM"}
            </button>
          )}
        </footer>
      </form>
    </dialog>
  );
}
