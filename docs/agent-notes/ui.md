# UI notes

Preact/TypeScript sources, generated bundles, HTTP client, VNF inventory, and console.

Part of the Rookery agent notes; the index and working rules are in
[`AGENTS.md`](../../AGENTS.md).

## Sources and generated bundles

UI sources live under `ui/src`; `make ui-build` typechecks with `tsc` and bundles with esbuild into
`internal/webui/static/build`, which is committed and embedded by `go:embed static`. Edit sources,
not generated bundles. `make build` builds the UI and Go binary; `make ui-watch` rebuilds on change.
SQL migrations (`internal/store/migrations`) also use `go:embed`; keep runtime assets inside those
trees and avoid CDNs. noVNC v1.7.0 is vendored under `internal/webui/static/novnc` (MPL 2.0) and is
imported as an external browser module by the console bundle; do not replace it with a CDN. The UI
is fully Preact/TypeScript: the console page (`ui/src/console`) and inventory tabs
(`ui/src/inventory/{vms,disks,media,networks,vnfs}`) are components, while `ui/src/inventory/app.ts`
is the typed tab/readiness shell. The shell and tab islands communicate through `rookery:*` window
CustomEvents (`vms-changed`, `add-vm`, `readiness-changed`, `networks-changed`, `interfaces-data`,
`interfaces-changed`, `add-network`, `open-tab`, `disks-data`, `disks-changed`, `add-disk`,
`media-data`, `media-changed`, `add-media`, `vnfs-data`, `vnfs-changed`, `vpp-ready`, `add-vnf`,
`refresh-networks`, `tab-changed`); keep these bridges in sync. Inventory routing is path-based
(`ui/src/inventory/router.ts`): tabs are `/vms`, `/disks`, `/media`, `/networks`, `/vnfs`; dialogs
use deep links such as `/vms/new`, `/vms/{uuid}/edit`, `/interfaces/{id}/acls`, and
`/vnfs/{id}/leases`. `internal/webui.Handler` must keep serving `index.html` for HTML navigations
that do not match an embedded asset, or refreshing a deep link returns 404.

## VNFs

The **VNFs** tab fetches `/api/dhcp-vnfs`, `/api/dns-vnfs`, `/api/nat44-vnfs`, and
`/api/bgp-vnfs` with `Promise.allSettled`, tags each record with its type, merges and sorts them by
name, and renders one table with one `rookery:vnfs-changed` event. A failing type keeps the
previous rows for that type and shows a partial-list banner instead of blanking the tab. The event
payload is the merged `VNF[]` list; `rookery:vnfs-data` accepts a pushed `VNF[]`, and
`rookery:add-vnf` carries `{ networkId, type? }` to open the create page, scoped to a network
and/or a type. The tab's header and empty state render one **Add** button per type
(`dhcpv4`, `dhcpv6`, `dns`, `nat44`, `bgp`); each opens `/vnfs/new?type=<type>`, which preselects
and locks the type. A generic `/vnfs/new` (no `type`) still shows the type selector.
`NetworksTab.tsx` consumes the same merged list and re-fetches the four endpoints.

Deep links stay `/vnfs/{id}/edit`, `/vnfs/{id}/leases`, `/vnfs/{id}/sessions`,
`/vnfs/{id}/bgp`, and `/vnfs/{id}/dns`; the route effect resolves the ID from the merged list, so
a refresh works. `new` and `edit` are full pages; leases, sessions, BGP status, and DNS records are
dialogs whose endpoints are `/api/dhcp-vnfs/{id}/leases`, `/api/nat44-vnfs/{id}/sessions`,
`/api/bgp-vnfs/{id}/status`, and `/api/dns-vnfs/{id}/record-views`.

`VNFPage.tsx` is the typed create/edit shell. It renders a per-type form (`DHCPVNFForm`,
`DNSVNFForm`, `NAT44VNFForm`, or `BGPVNFForm`) and per-type child editors: static assignments and
options for DHCP, records and forwarders for DNS, DNAT rules for NAT44, and advertised prefixes for
BGP. Saving a
new VNF creates the parent with `enabled=false`, writes child rows in delete-then-update-then-create
order, then sends the requested `enabled` transition once. Saving an edit sends only changed parent
scalars, then the child diff, then the enabled transition if it changed. There is no
disable/apply/enable cycle: each child write reloads the running runtime, and a failed child write
reloads the child lists and shows the server's error while the server has restored the previous
row and configuration. The parent diff compares protojson-omitted zeros and empty scalars as their
form defaults, so an unchanged parent is not sent. If a child write fails after a create, the page
keeps the new parent and switches to edit mode so the user can finish it instead of leaving an
unreachable orphan.

`make ui-test` bundles `ui/test/payload.test.ts` with esbuild and runs the create/update payload
tests (DNS integration on/off, canonical parent diff, clearing integration, and BGP defaults) plus
the workload filter helper tests.

## VM and LightVM filtering and bulk actions

The VMs tab and the LightVM instances sub-tab each render a client-side search input that filters
their table by name, description, and labels (tags), case-insensitively. Whitespace-separated terms
must all match, possibly across different fields. Filtering runs over the full loaded list, keeps
the sidebar/tab counts at the total, shows a "Showing X of Y" panel subtitle while active, and
shows a clearable no-match empty state instead of the first-run empty state. The shared matcher
lives in `ui/src/shared/filter.ts`; it does not add server-side query parameters.

Both tables also support row selection with a select-all checkbox for the visible filtered rows.
When rows are selected, `BulkActionBar` (`ui/src/shared/selection.tsx`) appears above the table and
offers Start, Stop, Restart, and Delete for VMs and LightVMs; VM Resume appears when a selected VM
is paused, and ephemeral LightVMs are excluded from bulk restart because stopping them terminates
their definition. Restart runs stop then start per target. Bulk actions run per selected row
through `Promise.allSettled`, keep failed rows selected, show a success toast and/or error banner,
and reload the list afterward. The selection and action columns stay sticky during horizontal table
scrolling so per-row actions remain reachable. Responsive tables use compact desktop spacing and
switch via a container query to labeled card rows with a select-all bar whenever their panel is
narrower than 1500px, placing all metadata and per-row actions in a single vertical card so no
horizontal scrolling is needed on small screens. Inventory panels otherwise fill the available main
area on wide screens instead of being capped to a narrow centered column.

Each VM grid also has a **Columns** dropdown (`ui/src/shared/columns.tsx`) that toggles optional
fields for both the table and card layouts. Selection, Name, and Actions stay fixed; visibility is
persisted per grid in localStorage (`rookery:ui:columns:vms` and `rookery:ui:columns:lightvm`) and
the **Show all** control restores every column.

## HTTP client

Inventory UI HTTP calls go through `ui/src/shared/api.ts`. It shares in-flight GETs, retries
transient failures after 1s/2s/4s/10s, then fails with an `APIError` naming the method and path.
Mutations only retry `429`/`503` to avoid duplicate creates. Do not add unbounded retries or
unguarded polling loops.

## VM console

`GET /ws/vms/{id}/vnc` proxies the WebSocket to the VM's VNC Unix socket. Keep the
`responseRecorder` in `internal/api/server.go` implementing `http.Hijacker` (and `Flush`), or
WebSocket upgrades break. The UI console page is `/console.html?vm=<uuid>` and uses the vendored
noVNC client. It includes a sticky-modifier virtual keyboard; key definitions use noVNC's `KeyTable`
keysyms and standard `KeyboardEvent.code` scancodes. The console **Paste** dialog can type text as
US keyboard events (the reliable fallback for guests without clipboard tools) or send it through
noVNC `clipboardPasteFrom`, optionally reads the browser clipboard, and falls back to a manual text
box when clipboard permissions are unavailable.
