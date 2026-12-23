/** Shared selection controls for VM and LightVM bulk action toolbars. */
import type { ComponentChildren } from "preact";
import { useEffect, useRef } from "preact/hooks";

/** SelectAllCheckboxProps are the props for the header select-all checkbox. */
type SelectAllCheckboxProps = {
  checked: boolean;
  indeterminate?: boolean;
  disabled?: boolean;
  label: string;
  onChange: (checked: boolean) => void;
};

/**
 * SelectAllCheckbox renders a table-header checkbox and forwards its checked state; indeterminate
 * is mirrored onto the native input so partially selected filtered lists are obvious.
 */
export function SelectAllCheckbox({
  checked,
  indeterminate = false,
  disabled = false,
  label,
  onChange,
}: SelectAllCheckboxProps) {
  const ref = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (ref.current) {
      ref.current.indeterminate = indeterminate && !checked;
    }
  }, [indeterminate, checked]);

  return (
    <input
      ref={ref}
      class="selection-checkbox"
      type="checkbox"
      aria-label={label}
      checked={checked}
      disabled={disabled}
      onChange={(event) => onChange(event.currentTarget.checked)}
    />
  );
}

/** BulkActionBarProps are the props for the selected-row action toolbar. */
type BulkActionBarProps = {
  selectedCount: number;
  busy?: boolean;
  onClear: () => void;
  children: ComponentChildren;
};

/**
 * BulkActionBar renders the selected-row count, caller-supplied bulk action buttons, and a clear
 * control above the table; it renders nothing when no rows are selected.
 */
export function BulkActionBar({
  selectedCount,
  busy = false,
  onClear,
  children,
}: BulkActionBarProps) {
  if (selectedCount <= 0) {
    return null;
  }
  return (
    <div
      class="bulk-action-bar"
      role="region"
      aria-label="Bulk actions"
      aria-busy={busy}
    >
      <span class="bulk-selection-count" aria-live="polite">
        {selectedCount} selected
      </span>
      <div class="bulk-actions">{children}</div>
      <button class="button ghost" type="button" disabled={busy} onClick={onClear}>
        Clear selection
      </button>
    </div>
  );
}
