package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrLightVMNotFound is returned when a LightVM does not exist.
	ErrLightVMNotFound = errors.New("lightvm not found")
	// ErrLightVMNameTaken is returned when a LightVM name is already in use.
	ErrLightVMNameTaken = errors.New("lightvm name already exists")
)

const (
	// DefaultLightVMAppend is the kernel command line used when a LightVM
	// definition does not set one.
	DefaultLightVMAppend = "console=hvc0 rdinit=/init"

	// MaxLightVMConfigFiles limits user-supplied files in the rookery-config
	// drive.
	MaxLightVMConfigFiles = 64
	// MaxLightVMConfigFileBytes limits one user-supplied config file.
	MaxLightVMConfigFileBytes = 1 << 20
	// MaxLightVMConfigFilesBytes limits the combined user config content.
	MaxLightVMConfigFilesBytes = 4 << 20
)

// LightVMEnvVar is one environment variable passed to a LightVM workload.
type LightVMEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// LightVMConfigFile is one user-supplied file in the rookery-config tar for a
// disk-backed LightVM. Names are relative to /run/rookery in the guest.
type LightVMConfigFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// LightVMConsole is one virtio-console port exposed by a LightVM.
type LightVMConsole struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	PortName string `json:"port_name"`
	Position int    `json:"position"`
}

// LightVMVirtioFSShare is one additional host directory exported to a LightVM.
type LightVMVirtioFSShare struct {
	ID       int64  `json:"id"`
	HostPath string `json:"host_path"`
	Tag      string `json:"tag"`
	ReadOnly bool   `json:"read_only"`
	Position int    `json:"position"`
}

// LightVM is a container-backed or disk-backed microVM definition. The store
// records it stopped; the API starts it after creation. Kernels and initramfs
// images must exist.
type LightVM struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	VCPUs          int    `json:"vcpus"`
	MemoryMB       int    `json:"memory_mb"`
	ConsoleEnabled bool   `json:"console_enabled"`
	// Ephemeral terminates the runtime when the guest exits and leaves the
	// definition's disks and network interfaces attached.
	Ephemeral           bool                   `json:"ephemeral"`
	CgroupClass         string                 `json:"cgroup_class,omitempty"`
	KernelID            int64                  `json:"kernel_id"`
	KernelName          string                 `json:"kernel_name"`
	InitramfsID         int64                  `json:"initramfs_id"`
	InitramfsName       string                 `json:"initramfs_name"`
	Image               string                 `json:"image"`
	Env                 []LightVMEnvVar        `json:"env"`
	ConfigFiles         []LightVMConfigFile    `json:"config_files"`
	ExecutablePath      string                 `json:"executable_path"`
	ExecutableScript    string                 `json:"executable_script"`
	ExecutableArgs      []string               `json:"executable_args"`
	Append              string                 `json:"append"`
	Consoles            []LightVMConsole       `json:"consoles"`
	Status              string                 `json:"status"`
	DesiredState        string                 `json:"desired_state"`
	LifecycleGeneration int64                  `json:"lifecycle_generation"`
	GroupMemberID       *int64                 `json:"group_member_id,omitempty"`
	GroupID             *int64                 `json:"group_id,omitempty"`
	GroupName           string                 `json:"group_name,omitempty"`
	KernelPath          string                 `json:"-"`
	InitramfsPath       string                 `json:"-"`
	DiskIDs             []int64                `json:"disk_ids,omitempty"`
	DiskSerials         map[int64]string       `json:"-"`
	Disks               []VMDisk               `json:"disks,omitempty"`
	VirtioFSShares      []LightVMVirtioFSShare `json:"virtiofs_shares,omitempty"`
	ReplaceDiskIDs      bool                   `json:"-"`
	InterfaceIDs        []int64                `json:"interface_ids,omitempty"`
	Interfaces          []VMInterface          `json:"interfaces,omitempty"`
	CreatedAt           time.Time              `json:"created_at"`
	UpdatedAt           time.Time              `json:"updated_at"`
}

// normalizeLightVMDiskIDs rejects non-positive disk IDs, removes duplicates in first-seen order,
// and enforces MaxWorkloadDisks, wrapping ErrInvalidDiskIDs on failure.
func normalizeLightVMDiskIDs(ids []int64) ([]int64, error) {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id < 1 {
			return nil, fmt.Errorf("%w: disk ids must be positive", ErrInvalidDiskIDs)
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) > MaxWorkloadDisks {
		return nil, fmt.Errorf("%w: at most %d disks are allowed", ErrInvalidDiskIDs, MaxWorkloadDisks)
	}
	return out, nil
}

// validateLightVMDeviceBudget enforces MaxLightVMDevices over the combined disk, interface, and
// share counts; on update an already-oversized LightVM may keep its device count but not grow it.
func validateLightVMDeviceBudget(existingDisks, existingInterfaces, existingShares, newDisks, newInterfaces, newShares int, create bool) error {
	newTotal := newDisks + newInterfaces + newShares
	existingTotal := existingDisks + existingInterfaces + existingShares
	limit := func() error {
		return fmt.Errorf("%w: %d devices requested, existing %d, limit %d",
			ErrLightVMDeviceLimit, newTotal, existingTotal, MaxLightVMDevices)
	}
	if create {
		if newTotal > MaxLightVMDevices {
			return limit()
		}
		return nil
	}
	if existingTotal > MaxLightVMDevices {
		if newTotal > existingTotal {
			return limit()
		}
		return nil
	}
	if newTotal > MaxLightVMDevices {
		return limit()
	}
	return nil
}

// normalizeLightVMVirtioFSShares validates each share (absolute existing host directory, tag
// format, no reserved "rootfs" tag, case-insensitive uniqueness) and returns cleaned copies with
// positions assigned, wrapping ErrInvalidVirtioFSShare.
func normalizeLightVMVirtioFSShares(shares []LightVMVirtioFSShare) ([]LightVMVirtioFSShare, error) {
	seenTags := make(map[string]struct{}, len(shares))
	out := make([]LightVMVirtioFSShare, 0, len(shares))
	for _, share := range shares {
		hostPath := strings.TrimSpace(share.HostPath)
		if hostPath == "" || strings.ContainsRune(hostPath, 0) {
			return nil, fmt.Errorf("%w: host_path is required", ErrInvalidVirtioFSShare)
		}
		if !filepath.IsAbs(hostPath) {
			return nil, fmt.Errorf("%w: host_path must be absolute", ErrInvalidVirtioFSShare)
		}
		hostPath = filepath.Clean(hostPath)
		info, err := os.Stat(hostPath)
		if err != nil {
			return nil, fmt.Errorf("%w: host_path %s: %v", ErrInvalidVirtioFSShare, hostPath, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%w: host_path %s is not a directory", ErrInvalidVirtioFSShare, hostPath)
		}
		tag := strings.TrimSpace(share.Tag)
		if !validLightVMShareTag(tag) {
			return nil, fmt.Errorf("%w: tag %q must match [A-Za-z0-9][A-Za-z0-9._-]* and be at most 64 characters", ErrInvalidVirtioFSShare, tag)
		}
		if strings.EqualFold(tag, "rootfs") {
			return nil, fmt.Errorf("%w: tag %q is reserved for the container rootfs", ErrInvalidVirtioFSShare, tag)
		}
		key := strings.ToLower(tag)
		if _, ok := seenTags[key]; ok {
			return nil, fmt.Errorf("%w: tag %q is duplicated", ErrInvalidVirtioFSShare, tag)
		}
		seenTags[key] = struct{}{}
		out = append(out, LightVMVirtioFSShare{
			HostPath: hostPath,
			Tag:      tag,
			ReadOnly: share.ReadOnly,
			Position: len(out),
		})
	}
	return out, nil
}

// NormalizeLightVMConfigFiles validates and trims user-supplied
// rookery-config files. Names are relative to /run/rookery in the guest, and
// "env" and "startup-cmd" are reserved for Rookery.
func NormalizeLightVMConfigFiles(values []LightVMConfigFile) ([]LightVMConfigFile, error) {
	if len(values) > MaxLightVMConfigFiles {
		return nil, fmt.Errorf("at most %d config files are allowed", MaxLightVMConfigFiles)
	}
	out := make([]LightVMConfigFile, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	total := 0
	for _, item := range values {
		name := strings.TrimSpace(item.Name)
		if err := validateLightVMConfigFileName(name); err != nil {
			return nil, err
		}
		if _, ok := seen[name]; ok {
			return nil, fmt.Errorf("config file %q is duplicated", name)
		}
		seen[name] = struct{}{}
		if len(item.Content) > MaxLightVMConfigFileBytes {
			return nil, fmt.Errorf("config file %q must be at most %d bytes", name, MaxLightVMConfigFileBytes)
		}
		total += len(item.Content)
		out = append(out, LightVMConfigFile{Name: name, Content: item.Content})
	}
	if total > MaxLightVMConfigFilesBytes {
		return nil, fmt.Errorf("config files must total at most %d bytes", MaxLightVMConfigFilesBytes)
	}
	for i := range out {
		for j := range out {
			if i == j {
				continue
			}
			if strings.HasPrefix(out[j].Name, out[i].Name+"/") {
				return nil, fmt.Errorf("config file %q conflicts with file %q", out[j].Name, out[i].Name)
			}
		}
	}
	return out, nil
}

// validateLightVMConfigFileName accepts a non-empty relative single-line name of at most 255 bytes
// with no empty, "." or ".." components, and rejects names whose first component is env or
// startup-cmd because Rookery reserves those in the guest.
func validateLightVMConfigFileName(name string) error {
	if name == "" {
		return errors.New("config file name is required")
	}
	if len(name) > 255 {
		return fmt.Errorf("config file name %q is too long", name)
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("config file name %q must be relative", name)
	}
	if strings.HasSuffix(name, "/") {
		return fmt.Errorf("config file name %q must not end with a slash", name)
	}
	if strings.ContainsAny(name, "\r\n\x00") {
		return fmt.Errorf("config file name %q must be a single line without NUL characters", name)
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("config file name %q has an invalid path component", name)
		}
	}
	switch parts[0] {
	case "env", "startup-cmd":
		return fmt.Errorf("config file name %q is reserved for Rookery", name)
	}
	return nil
}

// validLightVMShareTag reports whether tag is 1-64 characters, starts alphanumerically, and
// continues only with ASCII letters, digits, '.', '_' or '-'.
func validLightVMShareTag(tag string) bool {
	if tag == "" || len(tag) > 64 {
		return false
	}
	for index, char := range tag {
		switch {
		case char >= 'A' && char <= 'Z':
		case char >= 'a' && char <= 'z':
		case char >= '0' && char <= '9':
		case index > 0 && (char == '.' || char == '_' || char == '-'):
		default:
			return false
		}
	}
	return true
}

const lightVMSelect = `
	SELECT l.id, l.name, l.description, l.vcpus, l.memory_mb, l.console_enabled,
	       l.ephemeral, l.cgroup_class, l.kernel_id, k.name, k.path, l.initramfs_id, i.name,
	       i.path, l.image, l.env, l.config_files, l.executable_path, l.executable_script,
	       l.executable_args, l.append,
	       l.status, l.desired_state, l.lifecycle_generation, l.created_at, l.updated_at,
	       l.group_member_id, m.group_id, g.name
	FROM lightvms AS l
	JOIN lightvm_kernels AS k ON k.id = l.kernel_id
	JOIN lightvm_initramfs AS i ON i.id = l.initramfs_id
	LEFT JOIN lightvm_group_members AS m ON m.id = l.group_member_id
	LEFT JOIN lightvm_groups AS g ON g.id = m.group_id`

// ListLightVMs returns every LightVM ordered by name.
func (s *Store) ListLightVMs(ctx context.Context) ([]LightVM, error) {
	rows, err := s.db.QueryContext(ctx, lightVMSelect+` ORDER BY l.name COLLATE NOCASE, l.id`)
	if err != nil {
		return nil, fmt.Errorf("query lightvms: %w", err)
	}
	defer rows.Close()

	vms := make([]LightVM, 0)
	for rows.Next() {
		vm, err := scanLightVM(rows)
		if err != nil {
			return nil, err
		}
		vms = append(vms, vm)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate lightvms: %w", err)
	}
	if err := s.loadLightVMInterfaces(ctx, vms); err != nil {
		return nil, err
	}
	if err := s.loadLightVMConsoles(ctx, vms); err != nil {
		return nil, err
	}
	if err := s.loadLightVMDisks(ctx, vms); err != nil {
		return nil, err
	}
	if err := s.loadLightVMVirtioFSShares(ctx, vms); err != nil {
		return nil, err
	}
	return vms, nil
}

// ListReapableEphemeralLightVMs returns the minimal records for ephemeral
// LightVMs that have exited or are waiting for cleanup. The ephemeral reaper
// uses it instead of loading every attachment on each poll.
func (s *Store) ListReapableEphemeralLightVMs(ctx context.Context) ([]LightVM, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, status, desired_state
		FROM lightvms
		WHERE ephemeral = 1 AND status IN (?, ?, ?)
		ORDER BY id`, StatusRunning, StatusStarting, StatusTerminated)
	if err != nil {
		return nil, fmt.Errorf("query running ephemeral lightvms: %w", err)
	}
	defer rows.Close()

	vms := make([]LightVM, 0)
	for rows.Next() {
		var vm LightVM
		if err := rows.Scan(&vm.ID, &vm.Name, &vm.Status, &vm.DesiredState); err != nil {
			return nil, err
		}
		vms = append(vms, vm)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate running ephemeral lightvms: %w", err)
	}
	return vms, nil
}

// GetLightVM returns one LightVM by ID.
func (s *Store) GetLightVM(ctx context.Context, id string) (LightVM, error) {
	row := s.db.QueryRowContext(ctx, lightVMSelect+` WHERE l.id = ?`, id)
	vm, err := scanLightVM(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LightVM{}, ErrLightVMNotFound
	}
	if err != nil {
		return LightVM{}, err
	}
	items := []LightVM{vm}
	if err := s.loadLightVMInterfaces(ctx, items); err != nil {
		return LightVM{}, err
	}
	if err := s.loadLightVMConsoles(ctx, items); err != nil {
		return LightVM{}, err
	}
	if err := s.loadLightVMDisks(ctx, items); err != nil {
		return LightVM{}, err
	}
	if err := s.loadLightVMVirtioFSShares(ctx, items); err != nil {
		return LightVM{}, err
	}
	return items[0], nil
}

// CreateLightVM inserts a LightVM definition. Interface attachments are
// managed separately by SetLightVMInterfaces.
func (s *Store) CreateLightVM(ctx context.Context, vm LightVM) (LightVM, error) {
	if strings.TrimSpace(vm.ID) == "" {
		vm.ID = uuid.NewString()
	}
	if _, err := s.GetLightVMKernel(ctx, vm.KernelID); err != nil {
		return LightVM{}, err
	}
	if _, err := s.GetLightVMInitramfs(ctx, vm.InitramfsID); err != nil {
		return LightVM{}, err
	}
	if strings.TrimSpace(vm.Append) == "" {
		vm.Append = DefaultLightVMAppend
	}
	consoles := normalizeLightVMConsoles(vm.Consoles)
	if vm.Status == "" {
		vm.Status = StatusStopped
	}
	if vm.DesiredState == "" {
		vm.DesiredState = DesiredStopped
	}
	interfaceIDs, err := s.normalizeLightVMInterfaceIDs(ctx, vm.ID, vm.InterfaceIDs, vm.GroupMemberID)
	if err != nil {
		return LightVM{}, err
	}
	diskIDs, err := normalizeLightVMDiskIDs(vm.DiskIDs)
	if err != nil {
		return LightVM{}, err
	}
	serials, err := normalizeDiskSerials(diskIDs, vm.DiskSerials)
	if err != nil {
		return LightVM{}, err
	}
	if strings.TrimSpace(vm.Image) == "" && len(diskIDs) == 0 {
		return LightVM{}, ErrLightVMRootRequired
	}
	for _, diskID := range diskIDs {
		if err := s.checkDiskAvailableForAttach(ctx, diskID, "lightvm", vm.ID, vm.GroupMemberID); err != nil {
			return LightVM{}, err
		}
	}
	shares, err := normalizeLightVMVirtioFSShares(vm.VirtioFSShares)
	if err != nil {
		return LightVM{}, err
	}
	if err := validateLightVMDeviceBudget(0, 0, 0, len(diskIDs), len(interfaceIDs), len(shares), true); err != nil {
		return LightVM{}, err
	}
	envJSON, err := marshalLightVMEnv(vm.Env)
	if err != nil {
		return LightVM{}, err
	}
	configJSON, err := marshalLightVMConfigFiles(vm.ConfigFiles)
	if err != nil {
		return LightVM{}, err
	}
	argsJSON, err := marshalLightVMArgs(vm.ExecutableArgs)
	if err != nil {
		return LightVM{}, err
	}

	now := time.Now().UTC().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LightVM{}, fmt.Errorf("begin create lightvm: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var groupMemberID any
	if vm.GroupMemberID != nil {
		groupMemberID = *vm.GroupMemberID
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO lightvms
			(id, name, description, vcpus, memory_mb, console_enabled, ephemeral,
			 cgroup_class, kernel_id, initramfs_id, image, env, config_files,
			 executable_path, executable_script, executable_args, append, status, desired_state,
			 group_member_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		vm.ID, vm.Name, vm.Description, vm.VCPUs, vm.MemoryMB, vm.ConsoleEnabled, vm.Ephemeral,
		vm.CgroupClass, vm.KernelID, vm.InitramfsID, vm.Image, envJSON, configJSON,
		vm.ExecutablePath, vm.ExecutableScript, argsJSON, vm.Append, vm.Status, vm.DesiredState,
		groupMemberID, now, now,
	); err != nil {
		if isUniqueViolation(err) {
			return LightVM{}, fmt.Errorf("%w: %q", ErrLightVMNameTaken, vm.Name)
		}
		return LightVM{}, fmt.Errorf("insert lightvm: %w", err)
	}
	if err := insertLightVMInterfaces(ctx, tx, vm.ID, interfaceIDs); err != nil {
		return LightVM{}, err
	}
	for position, diskID := range diskIDs {
		if err := s.insertWorkloadDisk(ctx, tx, nil, vm.ID, diskID, position, serials[diskID]); err != nil {
			return LightVM{}, err
		}
	}
	if err := insertLightVMVirtioFSShares(ctx, tx, vm.ID, shares); err != nil {
		return LightVM{}, err
	}
	if err := insertLightVMConsoles(ctx, tx, vm.ID, consoles); err != nil {
		return LightVM{}, err
	}
	if err := tx.Commit(); err != nil {
		return LightVM{}, fmt.Errorf("commit create lightvm: %w", err)
	}
	return s.GetLightVM(ctx, vm.ID)
}

// UpdateLightVM replaces the editable fields of a LightVM. Interface
// attachments are managed separately by SetLightVMInterfaces.
func (s *Store) UpdateLightVM(ctx context.Context, vm LightVM) (LightVM, error) {
	if _, err := s.GetLightVMKernel(ctx, vm.KernelID); err != nil {
		return LightVM{}, err
	}
	if _, err := s.GetLightVMInitramfs(ctx, vm.InitramfsID); err != nil {
		return LightVM{}, err
	}
	existing, err := s.GetLightVM(ctx, vm.ID)
	if err != nil {
		return LightVM{}, err
	}
	consoles := normalizeLightVMConsoles(vm.Consoles)
	interfaceIDs, err := s.normalizeLightVMInterfaceIDs(ctx, vm.ID, vm.InterfaceIDs, existing.GroupMemberID)
	if err != nil {
		return LightVM{}, err
	}
	diskIDs, err := normalizeLightVMDiskIDs(vm.DiskIDs)
	if err != nil {
		return LightVM{}, err
	}
	replaceDisks := vm.ReplaceDiskIDs || len(vm.DiskIDs) > 0
	if !replaceDisks && len(vm.DiskSerials) > 0 {
		// A serial-only update still replaces the attachment rows so omitted
		// serials are cleared consistently.
		replaceDisks = true
		diskIDs = append([]int64(nil), existing.DiskIDs...)
	}
	if replaceDisks {
		for _, diskID := range diskIDs {
			if err := s.checkDiskAvailableForAttach(ctx, diskID, "lightvm", vm.ID, existing.GroupMemberID); err != nil {
				return LightVM{}, err
			}
		}
	} else {
		diskIDs = append([]int64(nil), existing.DiskIDs...)
		for _, diskID := range diskIDs {
			disk, err := s.GetDisk(ctx, diskID)
			if err != nil {
				return LightVM{}, err
			}
			// Keeping the existing attachment set only needs to confirm each
			// disk is still attached to this LightVM. Read-only disks may have
			// other workload owners.
			if !diskHasAttachment(disk, "lightvm", vm.ID) {
				return LightVM{}, fmt.Errorf("disk %d is not attached to this lightvm", diskID)
			}
		}
	}
	serials, err := normalizeDiskSerials(diskIDs, vm.DiskSerials)
	if err != nil {
		return LightVM{}, err
	}
	if strings.TrimSpace(vm.Image) == "" && len(diskIDs) == 0 {
		return LightVM{}, ErrLightVMRootRequired
	}
	shares, err := normalizeLightVMVirtioFSShares(vm.VirtioFSShares)
	if err != nil {
		return LightVM{}, err
	}
	if err := validateLightVMDeviceBudget(len(existing.Disks), len(existing.Interfaces), len(existing.VirtioFSShares),
		len(diskIDs), len(interfaceIDs), len(shares), false); err != nil {
		return LightVM{}, err
	}
	envJSON, err := marshalLightVMEnv(vm.Env)
	if err != nil {
		return LightVM{}, err
	}
	configJSON, err := marshalLightVMConfigFiles(vm.ConfigFiles)
	if err != nil {
		return LightVM{}, err
	}
	argsJSON, err := marshalLightVMArgs(vm.ExecutableArgs)
	if err != nil {
		return LightVM{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LightVM{}, fmt.Errorf("begin update lightvm: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE lightvms
		SET name = ?, description = ?, vcpus = ?, memory_mb = ?,
		    console_enabled = ?, ephemeral = ?, cgroup_class = ?, kernel_id = ?,
		    initramfs_id = ?, image = ?, env = ?, config_files = ?, executable_path = ?,
		    executable_script = ?, executable_args = ?, append = ?, desired_state = ?,
		    lifecycle_generation = lifecycle_generation + 1, updated_at = ?
		WHERE id = ?`,
		vm.Name, vm.Description, vm.VCPUs, vm.MemoryMB,
		vm.ConsoleEnabled, vm.Ephemeral, vm.CgroupClass, vm.KernelID,
		vm.InitramfsID, vm.Image, envJSON, configJSON, vm.ExecutablePath, vm.ExecutableScript,
		argsJSON, vm.Append, DesiredStopped, time.Now().UTC().UnixMilli(), vm.ID,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return LightVM{}, fmt.Errorf("%w: %q", ErrLightVMNameTaken, vm.Name)
		}
		return LightVM{}, fmt.Errorf("update lightvm: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return LightVM{}, fmt.Errorf("read updated lightvm rows: %w", err)
	}
	if affected == 0 {
		return LightVM{}, ErrLightVMNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM lightvm_interfaces WHERE lightvm_id = ?`, vm.ID); err != nil {
		return LightVM{}, fmt.Errorf("clear lightvm interfaces: %w", err)
	}
	if err := insertLightVMInterfaces(ctx, tx, vm.ID, interfaceIDs); err != nil {
		return LightVM{}, err
	}
	if replaceDisks {
		if _, err := tx.ExecContext(ctx, `DELETE FROM workload_disks WHERE lightvm_id = ?`, vm.ID); err != nil {
			return LightVM{}, fmt.Errorf("clear lightvm disks: %w", err)
		}
		for position, diskID := range diskIDs {
			if err := s.insertWorkloadDisk(ctx, tx, nil, vm.ID, diskID, position, serials[diskID]); err != nil {
				return LightVM{}, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM lightvm_virtiofs_shares WHERE lightvm_id = ?`, vm.ID); err != nil {
		return LightVM{}, fmt.Errorf("clear lightvm virtiofs shares: %w", err)
	}
	if err := insertLightVMVirtioFSShares(ctx, tx, vm.ID, shares); err != nil {
		return LightVM{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM lightvm_consoles WHERE lightvm_id = ?`, vm.ID); err != nil {
		return LightVM{}, fmt.Errorf("clear lightvm consoles: %w", err)
	}
	if err := insertLightVMConsoles(ctx, tx, vm.ID, consoles); err != nil {
		return LightVM{}, err
	}
	if err := tx.Commit(); err != nil {
		return LightVM{}, fmt.Errorf("commit update lightvm: %w", err)
	}
	return s.GetLightVM(ctx, vm.ID)
}

// SetLightVMStatus updates only the runtime status of a LightVM.
func (s *Store) SetLightVMStatus(ctx context.Context, id, status string) (LightVM, error) {
	if !ValidStatus(status) {
		return LightVM{}, fmt.Errorf("invalid status %q", status)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE lightvms
		SET status = ?, lifecycle_generation = lifecycle_generation + 1, updated_at = ?
		WHERE id = ?`,
		status, time.Now().UTC().UnixMilli(), id,
	)
	if err != nil {
		return LightVM{}, fmt.Errorf("update lightvm status: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return LightVM{}, fmt.Errorf("read updated lightvm rows: %w", err)
	}
	if affected == 0 {
		return LightVM{}, ErrLightVMNotFound
	}
	return s.GetLightVM(ctx, id)
}

// SetLightVMDesiredState records whether a LightVM should be running after an
// API or host restart.
func (s *Store) SetLightVMDesiredState(ctx context.Context, id, state string) (LightVM, error) {
	if !ValidDesiredState(state) {
		return LightVM{}, fmt.Errorf("invalid desired state %q", state)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE lightvms
		SET desired_state = ?, lifecycle_generation = lifecycle_generation + 1, updated_at = ?
		WHERE id = ?`,
		state, time.Now().UTC().UnixMilli(), id,
	)
	if err != nil {
		return LightVM{}, fmt.Errorf("update lightvm desired state: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return LightVM{}, fmt.Errorf("read updated lightvm rows: %w", err)
	}
	if affected == 0 {
		return LightVM{}, ErrLightVMNotFound
	}
	return s.GetLightVM(ctx, id)
}

// DeleteLightVM removes a LightVM and its interface join rows.
func (s *Store) DeleteLightVM(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM lightvms WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete lightvm: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read deleted lightvm rows: %w", err)
	}
	if affected == 0 {
		return ErrLightVMNotFound
	}
	return nil
}

// normalizeLightVMInterfaceIDs deduplicates interface IDs and validates that
// each interface exists, is not attached to a VM, and is not owned by another
// LightVM.
func (s *Store) normalizeLightVMInterfaceIDs(ctx context.Context, lightVMID string, interfaceIDs []int64, targetMemberID *int64) ([]int64, error) {
	seen := make(map[int64]struct{}, len(interfaceIDs))
	unique := make([]int64, 0, len(interfaceIDs))
	for _, interfaceID := range interfaceIDs {
		if interfaceID < 1 {
			return nil, ErrInterfaceNotFound
		}
		if _, ok := seen[interfaceID]; ok {
			continue
		}
		seen[interfaceID] = struct{}{}
		unique = append(unique, interfaceID)

		iface, err := s.GetInterface(ctx, interfaceID)
		if err != nil {
			return nil, err
		}
		if iface.AttachedVMID != nil {
			return nil, ErrInterfaceInUse
		}
		if iface.GroupMemberID != nil && (targetMemberID == nil || *targetMemberID != *iface.GroupMemberID) {
			return nil, ErrInterfaceInUse
		}
		if err := s.checkLightVMInterfaceUse(ctx, interfaceID, lightVMID); err != nil {
			return nil, err
		}
	}
	return unique, nil
}

// insertLightVMVirtioFSShares writes share rows in slice order using the position index, mapping a
// duplicate-tag unique violation to ErrInvalidVirtioFSShare.
func insertLightVMVirtioFSShares(ctx context.Context, tx *sql.Tx, lightVMID string, shares []LightVMVirtioFSShare) error {
	for position, share := range shares {
		readOnly := 0
		if share.ReadOnly {
			readOnly = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO lightvm_virtiofs_shares
				(lightvm_id, host_path, tag, read_only, position)
			VALUES (?, ?, ?, ?, ?)`,
			lightVMID, share.HostPath, share.Tag, readOnly, position); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: tag %q is already used", ErrInvalidVirtioFSShare, share.Tag)
			}
			return fmt.Errorf("insert lightvm virtiofs share: %w", err)
		}
	}
	return nil
}

// insertLightVMInterfaces attaches interface IDs to a LightVM in order, translating a foreign-key
// violation (such as an interface already claimed at write time) into ErrInterfaceInUse.
func insertLightVMInterfaces(ctx context.Context, tx *sql.Tx, lightVMID string, interfaceIDs []int64) error {
	for position, interfaceID := range interfaceIDs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO lightvm_interfaces (lightvm_id, interface_id, position)
			VALUES (?, ?, ?)`, lightVMID, interfaceID, position); err != nil {
			if isForeignKeyViolation(err) {
				return ErrInterfaceInUse
			}
			return fmt.Errorf("attach lightvm interface: %w", err)
		}
	}
	return nil
}

// normalizeLightVMConsoles trims console names and, when no consoles are supplied, returns the
// single default console named "console".
func normalizeLightVMConsoles(values []LightVMConsole) []LightVMConsole {
	if len(values) == 0 {
		return []LightVMConsole{{Name: "console"}}
	}
	consoles := make([]LightVMConsole, 0, len(values))
	for _, item := range values {
		consoles = append(consoles, LightVMConsole{Name: strings.TrimSpace(item.Name)})
	}
	return consoles
}

// insertLightVMConsoles writes console rows in order, deriving virtio console port names from the
// position and rejecting blank names or names already used by the same LightVM.
func insertLightVMConsoles(ctx context.Context, tx *sql.Tx, lightVMID string, consoles []LightVMConsole) error {
	for position, console := range consoles {
		name := strings.TrimSpace(console.Name)
		if name == "" {
			return errors.New("console name is required")
		}
		portName := "org.example.console"
		if position > 0 {
			portName = fmt.Sprintf("org.example.console.%d", position+1)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO lightvm_consoles (lightvm_id, name, port_name, position)
			VALUES (?, ?, ?, ?)`, lightVMID, name, portName, position); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("console %q already exists", name)
			}
			return fmt.Errorf("insert lightvm console: %w", err)
		}
	}
	return nil
}

// loadLightVMDisks fills LightVM.Disks and DiskIDs for the supplied records.
func (s *Store) loadLightVMDisks(ctx context.Context, vms []LightVM) error {
	if len(vms) == 0 {
		return nil
	}
	ids := make([]string, 0, len(vms))
	for _, vm := range vms {
		ids = append(ids, vm.ID)
	}
	byOwner, err := s.loadWorkloadDisks(ctx, "lightvm", ids)
	if err != nil {
		return err
	}
	for i := range vms {
		vms[i].Disks = byOwner[vms[i].ID]
		vms[i].DiskIDs = make([]int64, 0, len(vms[i].Disks))
		for _, disk := range vms[i].Disks {
			vms[i].DiskIDs = append(vms[i].DiskIDs, disk.ID)
		}
	}
	return nil
}

// loadLightVMVirtioFSShares fills LightVM.VirtioFSShares for the supplied records.
func (s *Store) loadLightVMVirtioFSShares(ctx context.Context, vms []LightVM) error {
	if len(vms) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT lightvm_id, id, host_path, tag, read_only, position
		FROM lightvm_virtiofs_shares
		ORDER BY lightvm_id, position, id`)
	if err != nil {
		return fmt.Errorf("query lightvm virtiofs shares: %w", err)
	}
	defer rows.Close()
	byVM := make(map[string][]LightVMVirtioFSShare)
	for rows.Next() {
		var (
			lightVMID string
			share     LightVMVirtioFSShare
			readOnly  int64
		)
		if err := rows.Scan(&lightVMID, &share.ID, &share.HostPath, &share.Tag, &readOnly, &share.Position); err != nil {
			return err
		}
		share.ReadOnly = readOnly != 0
		byVM[lightVMID] = append(byVM[lightVMID], share)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate lightvm virtiofs shares: %w", err)
	}
	for i := range vms {
		vms[i].VirtioFSShares = byVM[vms[i].ID]
		if vms[i].VirtioFSShares == nil {
			vms[i].VirtioFSShares = []LightVMVirtioFSShare{}
		}
	}
	return nil
}

// loadLightVMConsoles fills LightVM.Consoles for the supplied records.
func (s *Store) loadLightVMConsoles(ctx context.Context, vms []LightVM) error {
	if len(vms) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT lightvm_id, id, name, port_name, position
		FROM lightvm_consoles
		ORDER BY lightvm_id, position, id`)
	if err != nil {
		return fmt.Errorf("query lightvm consoles: %w", err)
	}
	defer rows.Close()

	byVM := make(map[string][]LightVMConsole)
	for rows.Next() {
		var (
			lightVMID string
			console   LightVMConsole
		)
		if err := rows.Scan(&lightVMID, &console.ID, &console.Name, &console.PortName, &console.Position); err != nil {
			return err
		}
		byVM[lightVMID] = append(byVM[lightVMID], console)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate lightvm consoles: %w", err)
	}
	for i := range vms {
		vms[i].Consoles = byVM[vms[i].ID]
		if vms[i].Consoles == nil {
			vms[i].Consoles = []LightVMConsole{}
		}
	}
	return nil
}

// loadLightVMInterfaces fills LightVM.Interfaces and InterfaceIDs for the
// supplied records.
func (s *Store) loadLightVMInterfaces(ctx context.Context, vms []LightVM) error {
	if len(vms) == 0 {
		return nil
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT li.lightvm_id, i.id, i.name, i.network_id, n.name,
		       i.socket_path, i.mac, i.sw_if_index, ai.name, ae.name
		FROM lightvm_interfaces AS li
		JOIN virtual_interfaces AS i ON i.id = li.interface_id
		JOIN networks AS n ON n.id = i.network_id
		LEFT JOIN acls AS ai ON ai.id = i.ingress_acl_id
		LEFT JOIN acls AS ae ON ae.id = i.egress_acl_id
		ORDER BY li.lightvm_id, li.position, i.id`)
	if err != nil {
		return fmt.Errorf("query lightvm interfaces: %w", err)
	}
	defer rows.Close()

	byVM := make(map[string][]VMInterface)
	for rows.Next() {
		var (
			vmID    string
			iface   VMInterface
			swIf    int64
			ingress sql.NullString
			egress  sql.NullString
		)
		if err := rows.Scan(
			&vmID, &iface.ID, &iface.Name, &iface.NetworkID, &iface.NetworkName,
			&iface.SocketPath, &iface.MAC, &swIf, &ingress, &egress,
		); err != nil {
			return err
		}
		iface.SwIfIndex = uint32(swIf)
		if ingress.Valid {
			iface.IngressACLName = ingress.String
		}
		if egress.Valid {
			iface.EgressACLName = egress.String
		}
		byVM[vmID] = append(byVM[vmID], iface)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate lightvm interfaces: %w", err)
	}

	for i := range vms {
		vms[i].Interfaces = byVM[vms[i].ID]
		vms[i].InterfaceIDs = make([]int64, 0, len(vms[i].Interfaces))
		for _, iface := range vms[i].Interfaces {
			vms[i].InterfaceIDs = append(vms[i].InterfaceIDs, iface.ID)
		}
	}
	return nil
}

// checkLightVMInterfaceUse reports whether an interface belongs to a LightVM
// other than exceptLightVMID. An empty exception rejects every attachment.
func (s *Store) checkLightVMInterfaceUse(ctx context.Context, interfaceID int64, exceptLightVMID string) error {
	query := `SELECT lightvm_id FROM lightvm_interfaces WHERE interface_id = ?`
	args := []any{interfaceID}
	if strings.TrimSpace(exceptLightVMID) != "" {
		query += ` AND lightvm_id <> ?`
		args = append(args, exceptLightVMID)
	}
	var owner string
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&owner)
	switch {
	case err == nil:
		return ErrInterfaceInUse
	case errors.Is(err, sql.ErrNoRows):
		return nil
	default:
		return fmt.Errorf("check lightvm interface usage: %w", err)
	}
}

// scanLightVM decodes one joined LightVM row, unmarshalling the env, config-file, and argument JSON
// columns into non-nil slices and converting millisecond timestamps to UTC.
func scanLightVM(s scanner) (LightVM, error) {
	var (
		vm         LightVM
		envJSON    string
		configJSON string
		argsJSON   string
		createdAt  int64
		updatedAt  int64
	)
	var groupMemberID sql.NullInt64
	var groupID sql.NullInt64
	var groupName sql.NullString
	if err := s.Scan(
		&vm.ID, &vm.Name, &vm.Description, &vm.VCPUs, &vm.MemoryMB,
		&vm.ConsoleEnabled, &vm.Ephemeral, &vm.CgroupClass, &vm.KernelID, &vm.KernelName,
		&vm.KernelPath, &vm.InitramfsID, &vm.InitramfsName, &vm.InitramfsPath,
		&vm.Image, &envJSON, &configJSON, &vm.ExecutablePath, &vm.ExecutableScript, &argsJSON, &vm.Append,
		&vm.Status, &vm.DesiredState, &vm.LifecycleGeneration, &createdAt, &updatedAt,
		&groupMemberID, &groupID, &groupName,
	); err != nil {
		return LightVM{}, err
	}
	if groupMemberID.Valid {
		id := groupMemberID.Int64
		vm.GroupMemberID = &id
	}
	if groupID.Valid {
		id := groupID.Int64
		vm.GroupID = &id
	}
	if groupName.Valid {
		vm.GroupName = groupName.String
	}
	if err := json.Unmarshal([]byte(envJSON), &vm.Env); err != nil {
		return LightVM{}, fmt.Errorf("decode lightvm environment: %w", err)
	}
	if err := json.Unmarshal([]byte(configJSON), &vm.ConfigFiles); err != nil {
		return LightVM{}, fmt.Errorf("decode lightvm config files: %w", err)
	}
	if err := json.Unmarshal([]byte(argsJSON), &vm.ExecutableArgs); err != nil {
		return LightVM{}, fmt.Errorf("decode lightvm arguments: %w", err)
	}
	if vm.Env == nil {
		vm.Env = []LightVMEnvVar{}
	}
	if vm.ConfigFiles == nil {
		vm.ConfigFiles = []LightVMConfigFile{}
	}
	if vm.ExecutableArgs == nil {
		vm.ExecutableArgs = []string{}
	}
	vm.CreatedAt = time.UnixMilli(createdAt).UTC()
	vm.UpdatedAt = time.UnixMilli(updatedAt).UTC()
	return vm, nil
}

// marshalLightVMEnv encodes environment variables as JSON, storing an empty JSON array when values
// is nil.
func marshalLightVMEnv(values []LightVMEnvVar) (string, error) {
	if values == nil {
		values = []LightVMEnvVar{}
	}
	data, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode lightvm environment: %w", err)
	}
	return string(data), nil
}

// marshalLightVMConfigFiles encodes config files as JSON, storing an empty JSON array when values
// is nil.
func marshalLightVMConfigFiles(values []LightVMConfigFile) (string, error) {
	if values == nil {
		values = []LightVMConfigFile{}
	}
	data, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode lightvm config files: %w", err)
	}
	return string(data), nil
}

// marshalLightVMArgs encodes executable arguments as JSON, storing an empty JSON array when values
// is nil.
func marshalLightVMArgs(values []string) (string, error) {
	if values == nil {
		values = []string{}
	}
	data, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode lightvm arguments: %w", err)
	}
	return string(data), nil
}
