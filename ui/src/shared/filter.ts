/** Case-insensitive client-side filtering for workload lists by title/name and labels/tags. */

/** SearchableWorkload is the set of fields matched by matchesWorkloadQuery. */
export type SearchableWorkload = {
  name: string;
  description?: string;
  labels?: string[];
};

/**
 * matchesWorkloadQuery returns true when every whitespace-separated term in query matches a
 * workload's name, description, or label (tags), ignoring case; an empty query matches everything.
 */
export function matchesWorkloadQuery(
  query: string,
  workload: SearchableWorkload
): boolean {
  const terms = query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter(Boolean);
  if (terms.length === 0) {
    return true;
  }
  const labels = Array.isArray(workload.labels) ? workload.labels : [];
  const haystack = [workload.name, workload.description || "", ...labels].map((value) =>
    value.toLowerCase()
  );
  return terms.every((term) => haystack.some((value) => value.includes(term)));
}
