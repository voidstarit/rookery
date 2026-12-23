/** Persisted grid-column visibility controls for inventory tables. */
import { useEffect, useRef, useState } from "preact/hooks";

/** ColumnOption describes one optional grid column by a stable ID and display label. */
export type ColumnOption<K extends string = string> = {
  id: K;
  label: string;
};

/**
 * normalizeVisibleColumns resolves stored column IDs to a set containing only current options,
 * returning all columns when no stored value was provided.
 */
export function normalizeVisibleColumns<K extends string>(
  stored: unknown,
  options: readonly ColumnOption<K>[]
): Set<K> {
  const valid = new Set(options.map((option) => option.id));
  if (!Array.isArray(stored)) {
    return new Set(valid);
  }
  const visible = new Set<K>();
  for (const item of stored) {
    if (typeof item === "string" && valid.has(item as K)) {
      visible.add(item as K);
    }
  }
  return visible;
}

/**
 * useVisibleColumns loads and persists the visible optional columns for one grid in localStorage.
 */
export function useVisibleColumns<K extends string>(
  storageKey: string,
  options: readonly ColumnOption<K>[]
) {
  const [visible, setVisible] = useState<Set<K>>(() => {
    try {
      const raw = window.localStorage.getItem(storageKey);
      if (raw === null) {
        return new Set(options.map((option) => option.id));
      }
      return normalizeVisibleColumns(JSON.parse(raw), options);
    } catch {
      return new Set(options.map((option) => option.id));
    }
  });

  const persist = (next: Set<K>) => {
    try {
      window.localStorage.setItem(storageKey, JSON.stringify([...next]));
    } catch {
      // Private browsing or disabled storage should not break column toggles.
    }
  };

  const toggleColumn = (id: K, checked: boolean) => {
    setVisible((current) => {
      const next = new Set(current);
      if (checked) {
        next.add(id);
      } else {
        next.delete(id);
      }
      persist(next);
      return next;
    });
  };

  const resetColumns = () => {
    const next = new Set(options.map((option) => option.id));
    persist(next);
    setVisible(next);
  };

  return { visible, toggleColumn, resetColumns };
}

/** ColumnPickerProps are the props for the column visibility dropdown. */
type ColumnPickerProps<K extends string> = {
  options: readonly ColumnOption<K>[];
  visible: ReadonlySet<K>;
  onToggle: (id: K, checked: boolean) => void;
  onReset: () => void;
};

/**
 * ColumnPicker renders a compact dropdown of checkboxes for choosing visible grid columns and
 * closes on outside click or Escape.
 */
export function ColumnPicker<K extends string>({
  options,
  visible,
  onToggle,
  onReset,
}: ColumnPickerProps<K>) {
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!open) {
      return;
    }
    const onPointerDown = (event: PointerEvent) => {
      if (rootRef.current && !rootRef.current.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setOpen(false);
      }
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [open]);

  return (
    <div class="column-picker" ref={rootRef}>
      <button
        class="button ghost column-picker-button"
        type="button"
        aria-expanded={open}
        title="Show or hide grid columns"
        onClick={() => setOpen((current) => !current)}
      >
        Columns
        <span class="column-picker-caret" aria-hidden="true">
          ▾
        </span>
      </button>
      {open ? (
        <div class="column-picker-menu" role="group" aria-label="Visible columns">
          <div class="column-picker-head">
            <span class="column-picker-title">Visible columns</span>
            <button class="row-action" type="button" onClick={onReset}>
              Show all
            </button>
          </div>
          <div class="column-picker-list">
            {options.map((option) => (
              <label class="column-picker-item" key={option.id}>
                <input
                  class="selection-checkbox"
                  type="checkbox"
                  checked={visible.has(option.id)}
                  onChange={(event) =>
                    onToggle(option.id, event.currentTarget.checked)
                  }
                />
                <span>{option.label}</span>
              </label>
            ))}
          </div>
        </div>
      ) : null}
    </div>
  );
}
