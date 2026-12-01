export type Filter = {
  since?: string;
  q?: string;
  sort?: string;
  preset?: string;
  from?: string;
  to?: string;
  seen_from?: string;
  seen_to?: string;
  include?: Record<string, string[]>;
  exclude?: Record<string, string[]>;
};
export type Dimension = {
  key: string;
  label: string;
  description: string;
  multiSelect: boolean;
  pendingValue: string;
  options?: { value: string }[];
  groups?: { label: string; options: string[] }[];
};
export type Topic = {
  name: string;
  rule: string;
  from: string;
  threshold: number;
  statuses: string[];
  types: string[];
  schema: { version: string; dimensions: Dimension[] };
};
export type User = { id: string; name: string; role: string };
export type Reading = {
  paper: string;
  reading: string;
  tags: string[];
  updated: string;
};
export type SavedView = { topic?: string; name: string; filters: Filter; updated: string };
export type Personal = { papers: Reading[]; views: SavedView[] };
export type Hit = {
  id: string;
  title: string;
  title_zh: string;
  venue: string;
  track: string;
  published: string;
  first_seen_at: string;
  changed_at?: string;
  status: string;
  conflict: boolean;
  sources: string[];
  publication_status: string;
  paper_type: string;
  facet_tags: string[];
};
export type Result = {
  papers: Hit[];
  total: number;
  counts: Record<string, Record<string, number>>;
  next?: string;
};
export type Card = {
  for: string;
  against: string;
  quote: string;
  reason: string;
  check: string;
  links: string[];
};
export type Verdict = {
  status: string;
  paper_type: string;
  depth?: string;
  title_zh: string;
  summary: string;
  facets: Record<string, string[]>;
  card?: Card;
};
export type Note = {
  identifiers?: Record<string, string>;
  source: string;
  key: string;
  url: string;
  venue: string;
  title: string;
  track?: string;
  authors: string[];
  published?: string;
  preprint_date?: string;
  online_date?: string;
  print_date?: string;
  version?: string;
  abstract?: string;
  license?: string;
  fetched_at: string;
};
export type Detail = {
  id: string;
  title: string;
  venue: string;
  track?: string;
  authors: string[];
  identifiers: Record<string, string>;
  abstract: { text?: string; source?: string; url?: string; license?: string };
  has_field_conflict: boolean;
  published?: string;
  canonical_venue: string;
  publication_status: string;
  preprint_date?: string;
  online_date?: string;
  print_date?: string;
  observations: Note[];
  related: { id: string; kind: string }[];
  similar?: { id: string }[];
  assessment?: {
    review: Partial<Verdict>;
    manual: boolean;
    card: Verdict | null;
    stage: string;
    status: string;
    message: string;
    corrections: { field: string; value: unknown; reason: string }[];
    routing: {at:string;reason:string;categories?:string[]}[];
  };
};
export type Checkpoint = {
  id: string;
  source: string;
  path: string;
  selector: string;
  venue?: string;
  mode: string;
  from: string;
  to: string;
  basis: string;
  status: string;
  pages: number;
  records: number;
  rejected: number;
  last_error?: string;
  budget_blocked?: boolean;
  awaiting_publication?: boolean;
  has_cursor: boolean;
  run_after: string;
};
export type CoverageGroup = {
  source: string;
  venue: string;
  path: string;
  basis: string;
  completed: number;
  empty: number;
  queued: number;
  running: number;
  interrupted: number;
  awaiting_publication: number;
  periods: { from: string; to: string }[];
};
export type Source = {
  source: string;
  kind: string;
  selector: string;
  venue: string;
  basis: string;
  enabled: boolean;
  year?: number;
};
export type RefSet = {
  id: string;
  name: string;
  items: number;
  origin: string;
};
export type Totals = {
  all: number;
  eligible: number;
  found: number;
  reasons: Record<string, number>;
  agreement: Record<string, { compared: number; equal: number }>;
};
export type Report = {
  totals: Totals;
  previous?: Totals;
  items: {
    key: string;
    title: string;
    reason: string;
    paper?: string;
    actual?: string;
    expected: Record<string, string[]>;
    differences?: string[];
  }[];
  matching: number;
};
export const emptyPersonal = (): Personal => ({ papers: [], views: [] });
export const readings = ["未读", "在读", "已读", "已隐藏"];
export const topicSlug = new URLSearchParams(location.search).get("topic") || "llm-agent";
export const sourceNames = ["acl", "arxiv", "biorxiv", "crossref", "dblp", "europepmc", "medrxiv", "openalex", "openreview", "pubmed", "semanticscholar", "unpaywall"];
export function openTopic(slug: string) {
  const url = new URL(location.href);
  url.searchParams.set("topic", slug);
  if (url.hash.startsWith("#paper/")) url.hash = "";
  sessionStorage.setItem("glean.focusTopic", slug);
  location.assign(url.href);
}

const filterKey = "glean.filters." + topicSlug;
export function topicFilters(): { filter: Filter; history: Filter[] } {
  try {
    const saved = JSON.parse(sessionStorage.getItem(filterKey) || "null");
    if (saved?.filter && Array.isArray(saved.history)) return saved;
  } catch { /* Use the default list when the tab's stored value is unreadable. */ }
  return { filter: { sort: "published" }, history: [] };
}
export function rememberFilters(filter: Filter, history: Filter[]) {
  sessionStorage.setItem(filterKey, JSON.stringify({ filter, history }));
}
export function localData(): Personal {
  try {
    const v = JSON.parse(localStorage.getItem("glean.personal.v1") || "null");
    return Array.isArray(v?.papers) && Array.isArray(v.views)
      ? v
      : emptyPersonal();
  } catch {
    return emptyPersonal();
  }
}
export async function api<T>(
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const url = new URL("/api/" + path, location.origin);
  url.searchParams.set("topic", topicSlug);
  const response = await fetch(url, {
    method: body === undefined ? "GET" : "POST",
    credentials: "same-origin",
    signal,
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!response.ok)
    throw new Error((await response.text()).trim() || "请求失败，请重试");
  return response.json();
}
export function safeURL(s?: string) {
  try {
    const u = new URL(s || "");
    return ["https:", "http:"].includes(u.protocol) ? u.href : undefined;
  } catch {
    return undefined;
  }
}
export const date = (s?: string) => (s ? s.slice(0, 10) : "待核");
export function options(d: Dimension) {
  return [
    ...(d.options || []).map((x) => x.value),
    ...(d.groups || []).flatMap((g) => g.options),
  ];
}
