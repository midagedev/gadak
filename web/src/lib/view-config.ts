/*
 * Issue Navigator — view config (filters + display) types/serialize/parse ([explore])
 *
 * "View = serialized filter+display object" (work spec). This module is the single
 * schema definition.
 *  - Round-trip URL hash query params ↔ ViewConfig (setParams writes, router.params restores)
 *  - Same shape serializes into saved views (personal localStorage / team API);
 *    server treats config as opaque JSON
 *
 * Principle: filters are "what" (multi-value OR + booleans + ranges + text);
 *  display is "how" (grouping/sort). Independent axes; both computed as local
 *  derivations (no server round-trip).
 */

import { config, feature, type GadakFeatures } from './config'
import { columnLabel, type ColumnLabelKey } from './i18n'
import { knownCategory, type StatusCategory } from './status-category'
import type { DeployState, FlowSummary, IssueLite } from './types'

/* ── Filter state ── */

/** Multi-value filter fields (OR within a field, AND across fields). */
export interface ViewFilters {
  status_category: string[] // new | inprogress | done (effective buckets)
  status: string[] // Raw Jira status strings
  /** Compatibility name: values are Jira account IDs when available, legacy emails otherwise. */
  assignee_email: string[]
  /** Compatibility name: values are Jira account IDs when available, legacy emails otherwise. */
  reporter_email: string[]
  /**
   * Who touched the issue — comment, changelog entry, or dev-panel link
   * (row's actor_ids, the server's issue_actors view). Values are Jira
   * account IDs, never display names. URL `ac`.
   */
  actor: string[]
  team_group: string[]
  labels: string[]
  priority: string[]
  severity: string[]
  issue_type: string[]
  components: string[]
  fix_versions: string[]
  /** Sprint ids (as strings — the URL and JQL carry them that way) and
   *  sprint states; `none` in `sprint_state` is the backlog, issues in no
   *  sprint (jql.SprintStateNone). Mirrors jql.Filter (GDK-1656). */
  sprint_ids: string[]
  sprint_state: string[]
  qa_run: string[]
  qa_suite: string[]
  qa_impact: string[]
  deploy_state: string[] // Deploy stage (merged/dev/qa_preview/qa/prod)
  jira_project: string[] // issue_key prefix (ABC / XYZ ...)
  source_project: string[]
  /**
   * Negation twins of the two project axes (GDK-438): the include list
   * narrows first, then these subtract (a value in both lists is excluded —
   * exclude wins). Empty = no constraint. URL `pjn` / `spjn`.
   */
  jira_project_not: string[]
  source_project_not: string[]
  /** GDK-771: every visible multi axis has a negation twin. */
  status_category_not: string[]
  status_not: string[]
  assignee_email_not: string[]
  reporter_email_not: string[]
  actor_not: string[]
  team_group_not: string[]
  labels_not: string[]
  priority_not: string[]
  severity_not: string[]
  issue_type_not: string[]
  components_not: string[]
  fix_versions_not: string[]
  sprint_ids_not: string[]
  sprint_state_not: string[]
  qa_run_not: string[]
  qa_suite_not: string[]
  qa_impact_not: string[]
  deploy_state_not: string[]
  /**
   * Exact issue keys, given order. URL `ks` (comma-joined, uppercased).
   * Empty = no constraint. Agent ranking when no explicit sort is set.
   * Unset grouping defaults to none so that order is not shredded into buckets.
   */
  keys: string[]
  /**
   * Exact parent issue keys. URL `pk` (comma-joined). Case-insensitive.
   * Empty = no constraint. Hidden from the facet picker (same as `keys`).
   */
  parent: string[]
  /**
   * Axes whose field must hold a value (keys of NOT_EMPTY_FIELDS). URL `ne`.
   * JQL's != and `not in` leave out rows whose field is empty; an exclude chip
   * keeps them, so a JQL exclusion sets this beside the `_not` twin.
   * Mirrors jql.Filter.NotEmpty.
   */
  not_empty: string[]
  /**
   * Discovered custom-field axes, keyed by spec alias. Which axes exist comes
   * from bootstrap field_specs, not from this schema — a board that uses 30
   * fields gets 30 possible axes, one that uses 2 gets 2. Serialized as
   * `f.<alias>` URL params.
   */
  fields: Record<string, string[]>
  // Boolean flags
  reopened: boolean
  unassigned: boolean
  stale: boolean
  /**
   * Identity flags (my-work pack): evaluated through person-match.ts, never a
   * bare email compare. `mine` = assigned to this account; `delegated` =
   * reported by this account and held by someone else. Unidentified, both
   * match nothing — an empty list, never the whole pool. URL tokens ride the
   * same `fl` list as the other flags.
   */
  mine: boolean
  delegated: boolean
  // Date ranges, inclusive. A bound is a day (YYYY-MM-DD) or, from JQL, a UTC
  // time. null = unset
  created_from: string | null
  created_to: string | null
  updated_from: string | null
  updated_to: string | null
  due_from: string | null
  due_to: string | null
  resolved_from: string | null
  resolved_to: string | null
  // Local text query (instant match on key/title/assignee/labels)
  q: string
}

/** Date-range axes (URL cf/ct, uf/ut, df/dt, rf/rt). */
export type RangeField = 'created' | 'updated' | 'due' | 'resolved'

/*
 * Grouping and sort are URL-facing closed sets: the `as const` array owns the
 * union AND the runtime guard (isGroupBy / isSortKey below read the same
 * array), the PLACE_PARAM_KEYS pattern from url-state.ts. Before GDK-825 the
 * union and the guard were two hand lists — an axis added to the type
 * compiled green while the URL parser silently dropped it.
 */
export const GROUP_BY_VALUES = [
  'none',
  'status_category',
  'status',
  'assignee',
  'actor',
  'priority',
  'severity',
  'team_group',
  'product',
  'issue_type',
  'development_test_result',
  'qa_impact',
  'source_project',
  'epic',
] as const
export type GroupBy = (typeof GROUP_BY_VALUES)[number]

/*
 * Layout is the second reading of one view (GDK-1175): the same filtered,
 * sorted, grouped issues, laid down the page or across it. It rides the view
 * grammar rather than a place param because it describes the view — a saved
 * view that says "board" opens as a board for whoever opens it.
 */
export const LAYOUT_VALUES = ['list', 'board'] as const
export type Layout = (typeof LAYOUT_VALUES)[number]

// 'relevance' = rank by search relevance when a query is present. Auto-promoted from
// the default sort (updated); only serialized into the URL when explicitly chosen
// (older URLs do not know relevance — keep backward compatible).
export const SORT_KEY_VALUES = [
  'updated',
  'created',
  // When the current status began (status_changed_at) — the aging axis
  // (THEORY.md T4). Asc = longest in status first; a missing stamp sorts
  // last in both directions (no evidence, not "oldest").
  'status_changed',
  // When work started (started_at, v43; status_changed_at when the mirror
  // has no start) — work item age in the flow canon's sense (THEORY.md T4,
  // second literature round 2026-09-07). Asc = longest underway first; a
  // missing stamp sorts last in both directions.
  'started',
  'due',
  'priority',
  'reopen_count',
  'relevance',
  'keys',
] as const
export type SortKey = (typeof SORT_KEY_VALUES)[number]
export type SortDir = 'asc' | 'desc'

/**
 * The catalog's own default order, named once (GDK-1992).
 *
 * It was spelled three times as a bare `'updated'` — in `defaultDisplay()`,
 * in `configToParams` (which omits the param when the value equals it) and in
 * `effectiveSort` (which reads "equals the default" as "unset" and promotes
 * to relevance during search). Three copies of one decision is how a default
 * becomes unmovable.
 *
 * `priority` asc since 2026-09-18: the list answers "what matters", not "what
 * moved". The latter is what a generic activity feed defaults to, and it is
 * the reading the phone had already rejected for a triage surface — it sorted
 * by priority and ignored `display` outright, which is how four built-in
 * views lost the order they were written with. With the two defaults agreed,
 * a view that chose nothing reads the same on both surfaces and the phone can
 * simply follow `display`.
 */
export const DEFAULT_SORT: SortKey = 'priority'
export const DEFAULT_DIR: SortDir = 'asc'
/**
 * The catalog's grouping axis, named here for the same reason as the two
 * above (GDK-1993): `defaultDisplay()` spelled it, `defaultGroupBy` spelled
 * it again as the non-keys branch, and `configToParams` compared against a
 * third copy. It is `status_category` and did not move — unlike the order,
 * the two surfaces never disagreed about the cut; the phone simply was not
 * reading it.
 */
export const DEFAULT_GROUP_BY: GroupBy = 'status_category'

/* ── List columns (trailing fields shown on a row) ──
 *  Layout is "keep dense rows + field on/off" — only checked columns render on the right.
 *  Column set is part of display, so it serializes into URL and saved views (per-view columns).
 */
const COLUMN_KEYS_ALL = [
  'assignee',
  'updated',
  'labels',
  'reopen',
  'stale',
  'qa_impact',
  'deploy',
  'severity',
  'issue_type',
  'status',
  'reporter',
  'comment_count',
  'fix_versions',
  'components',
  'created',
  'due',
  'environment',
  'team_group',
  'dev_test_result',
] as const
export type ColumnKey = (typeof COLUMN_KEYS_ALL)[number]
type _ColumnLabelParity = ColumnKey extends ColumnLabelKey
  ? ColumnLabelKey extends ColumnKey
    ? true
    : never
  : never
const _columnLabelParity: _ColumnLabelParity = true
void _columnLabelParity

/** Column catalog entry (label from active locale). */
export interface ColumnDef {
  key: ColumnKey
  label: string
}

/** Labels computed at call time for the active locale. */
function COLUMNS(): ColumnDef[] {
  return COLUMN_KEYS_ALL.map((key) => ({ key, label: columnLabel(key) }))
}

const COLUMN_KEYS = COLUMN_KEYS_ALL as readonly ColumnKey[]

/** Columns tied to optional features — drop from the catalog when the flag is off. */
const COLUMN_FEATURE: Partial<Record<ColumnKey, keyof GadakFeatures>> = {
  qa_impact: 'qa',
  deploy: 'deploy',
  team_group: 'teamGroups',
}

function columnEnabled(key: ColumnKey): boolean {
  const f = COLUMN_FEATURE[key]
  return !f || feature(f)
}

/** Catalog the columns menu exposes (excludes columns for disabled features). */
export function columnCatalog(): ColumnDef[] {
  return COLUMNS().filter((c) => columnEnabled(c.key))
}

const DEFAULT_COLUMN_KEYS: ColumnKey[] = [
  'assignee',
  'updated',
  'labels',
  'reopen',
  'stale',
  'qa_impact',
  'deploy',
]

/** Default visible columns — matches current row behavior (conditional badges only when data exists). */
export function defaultColumns(): ColumnKey[] {
  return DEFAULT_COLUMN_KEYS.filter(columnEnabled)
}

function isColumnKey(v: string): v is ColumnKey {
  return (COLUMN_KEYS as readonly string[]).includes(v)
}

/** Normalize an arbitrary key list into catalog order (valid+enabled only; empty list allowed = all off). */
export function orderColumns(keys: readonly string[]): ColumnKey[] {
  const set = new Set(keys.filter(isColumnKey) as ColumnKey[])
  return COLUMN_KEYS.filter((k) => set.has(k) && columnEnabled(k))
}

export interface ViewDisplay {
  /** Down the page ('list') or across it ('board'). Default 'list'. */
  layout: Layout
  group_by: GroupBy
  sort: SortKey
  dir: SortDir
  columns: ColumnKey[]
}

export interface ViewConfig {
  filters: ViewFilters
  display: ViewDisplay
}

/* ── Multi-value field list (reused by meta-driven logic) ── */

export const MULTI_FIELDS = [
  'status_category',
  'status',
  'assignee_email',
  'reporter_email',
  'actor',
  'team_group',
  'labels',
  'priority',
  'severity',
  'issue_type',
  'components',
  'fix_versions',
  'sprint_ids',
  'sprint_state',
  'qa_run',
  'qa_suite',
  'qa_impact',
  'deploy_state',
  'jira_project',
  'source_project',
  'keys',
  'parent',
  'not_empty',
] as const
export type MultiField = (typeof MULTI_FIELDS)[number]

/** Serialized as a multi-value param but not offered as a facet picker. */
const HIDDEN_FIELDS = ['keys', 'parent', 'not_empty'] as const
type HiddenField = (typeof HIDDEN_FIELDS)[number]
export const HIDDEN_MULTI: ReadonlySet<MultiField> = new Set(HIDDEN_FIELDS)

/** The values `not_empty` takes, and the filter field whose name each one shows. */
export const NOT_EMPTY_FIELDS = {
  assignee: 'assignee_email',
  reporter: 'reporter_email',
  priority: 'priority',
  labels: 'labels',
  components: 'components',
  fix_versions: 'fix_versions',
  sprint: 'sprint_ids',
} as const satisfies Record<string, MultiField>

/* ── Multi-value negation axes (GDK-438, extended to every visible axis by
 *  GDK-771) ──
 *  `<field>_not` excludes values after the include list has narrowed
 *  (intersection minus difference; exclude wins on overlap). These are NOT
 *  part of MULTI_FIELDS — that list drives the filter menu / facets / chips
 *  as include axes. The negation twins ride along in the same components
 *  via negationOf(). Every visible multi axis is negatable; keys/parent are
 *  hidden (not facet pickers) and dynamic `f.*` axes have no twin — the
 *  half-adoption era's "No exclude" label is gone with the halves.
 *  The base/twin/URL-key maps are all derived from this one list.
 */
export const NEGATABLE_MULTI = MULTI_FIELDS.filter(
  (f): f is Exclude<MultiField, HiddenField> => !HIDDEN_MULTI.has(f),
)
export type NegatableField = (typeof NEGATABLE_MULTI)[number]
export type NegationField = `${NegatableField}_not`

export const NEGATION_FIELDS: readonly NegationField[] = NEGATABLE_MULTI.map(
  (f): NegationField => `${f}_not`,
)

/** Which include field a negation field subtracts from. */
export const NEGATION_BASE = Object.fromEntries(
  NEGATABLE_MULTI.map((f) => [`${f}_not`, f]),
) as Record<NegationField, NegatableField>

/** The negation twin of a multi field, or null when the axis is include-only. */
export function negationOf(field: MultiField): NegationField | null {
  return HIDDEN_MULTI.has(field) ? null : (`${field}_not` as NegationField)
}

/**
 * Max keys accepted from a URL or saved view.
 * Same ceiling as `MaxKeys` in internal/jql/types.go (CLI CheckKeyLimit /
 * KeyLimitMessage). The two constants are one contract; view-config.test.ts
 * "KEYS_CAP matches jql.MaxKeys" fails if they drift.
 *
 * Truncation keeps the first KEYS_CAP after trim / uppercase / first-wins.
 * It is not silent: `normalizeKeys` / `parseView` return `given` (unique
 * count before the cap). On a live view, `filters.keysNormalization` is
 * the one-step answer to "why is this smaller than the ks I asked for?".
 */
export const KEYS_CAP = 500

/** Result of cap + first-wins de-dupe. Callers must take `.keys`; `.given` is in the same object. */
export interface NormalizedKeys {
  /** First KEYS_CAP unique keys, first-wins order. */
  keys: string[]
  /**
   * Unique keys after trim/uppercase/first-wins, before the cap.
   * `given > keys.length` means truncation. Equal (including 0 and KEYS_CAP)
   * means none. Same number CheckKeyLimit sees after SplitKeys.
   */
  given: number
}

/** Trim, uppercase, de-dupe (first wins), cap. Order is meaning. */
export function normalizeKeys(keys: readonly string[]): NormalizedKeys {
  const out: string[] = []
  const seen = new Set<string>()
  for (const raw of keys) {
    const k = raw.trim().toUpperCase()
    if (!k || seen.has(k)) continue
    seen.add(k)
    if (out.length < KEYS_CAP) out.push(k)
  }
  return { keys: out, given: seen.size }
}

/** Filter fields from optional features — invalid in both filter menu and URL when flag is off. */
const FIELD_FEATURE: Partial<Record<MultiField, keyof GadakFeatures>> = {
  team_group: 'teamGroups',
  qa_run: 'qa',
  qa_suite: 'qa',
  qa_impact: 'qa',
  deploy_state: 'deploy',
}

export function fieldEnabled(field: MultiField): boolean {
  const f = FIELD_FEATURE[field]
  return !f || feature(f)
}

/** Fields the filter menu exposes (excludes fields for disabled features). */
export function filterFields(): MultiField[] {
  return MULTI_FIELDS.filter((f) => !HIDDEN_MULTI.has(f) && fieldEnabled(f))
}

/** Grouping axes from optional features. */
const GROUP_FEATURE: Partial<Record<GroupBy, keyof GadakFeatures>> = {
  team_group: 'teamGroups',
  product: 'teamGroups',
  qa_impact: 'qa',
}

export function groupByEnabled(by: GroupBy): boolean {
  const f = GROUP_FEATURE[by]
  return !f || feature(f)
}

const FLAG_FIELDS = ['reopened', 'unassigned', 'stale', 'mine', 'delegated'] as const
export type FlagField = (typeof FLAG_FIELDS)[number]

/* ── Defaults ── */

export function emptyFilters(): ViewFilters {
  return {
    status_category: [],
    status: [],
    assignee_email: [],
    reporter_email: [],
    actor: [],
    team_group: [],
    labels: [],
    priority: [],
    severity: [],
    issue_type: [],
    components: [],
    fix_versions: [],
    sprint_ids: [],
    sprint_state: [],
    qa_run: [],
    qa_suite: [],
    qa_impact: [],
    deploy_state: [],
    jira_project: [],
    source_project: [],
    jira_project_not: [],
    source_project_not: [],
    status_category_not: [],
    status_not: [],
    assignee_email_not: [],
    reporter_email_not: [],
    actor_not: [],
    team_group_not: [],
    labels_not: [],
    priority_not: [],
    severity_not: [],
    issue_type_not: [],
    components_not: [],
    fix_versions_not: [],
    sprint_ids_not: [],
    sprint_state_not: [],
    qa_run_not: [],
    qa_suite_not: [],
    qa_impact_not: [],
    deploy_state_not: [],
    keys: [],
    parent: [],
    not_empty: [],
    fields: {},
    reopened: false,
    unassigned: false,
    stale: false,
    mine: false,
    delegated: false,
    created_from: null,
    created_to: null,
    updated_from: null,
    updated_to: null,
    due_from: null,
    due_to: null,
    resolved_from: null,
    resolved_to: null,
    q: '',
  }
}

export function defaultDisplay(): ViewDisplay {
  return {
    // Layout belongs to the view (GDK-1249): applying a view takes its
    // layout (unset = list); filter changes — search included — leave it be.
    layout: 'list',
    group_by: DEFAULT_GROUP_BY,
    // Named above, beside SORT_KEY_VALUES: a default spelled here and
    // compared against in configToParams is two owners of one decision.
    sort: DEFAULT_SORT,
    dir: DEFAULT_DIR,
    columns: defaultColumns(),
  }
}

/**
 * Grouping used when the URL / saved view did not name one.
 * Keys views stay flat so `views open --keys` first-seen order is the
 * painted order. An explicit `g=` or a saved `group_by` still wins.
 * `keys` is optional: Jira-imported views and pre-keys saved views omit it,
 * and SidebarNav calls configToParams on those at boot.
 */
export function defaultGroupBy(filters: { keys?: readonly string[] } | null | undefined): GroupBy {
  return (filters?.keys?.length ?? 0) > 0 ? 'none' : DEFAULT_GROUP_BY
}

export function emptyConfig(): ViewConfig {
  return { filters: emptyFilters(), display: defaultDisplay() }
}

const RANGE_AXES = ['created', 'updated', 'due', 'resolved'] as const

/** Independent copy of a filter bag (arrays cloned). */
export function cloneFilters(f: ViewFilters): ViewFilters {
  const out = emptyFilters()
  Object.assign(out, f)
  for (const field of MULTI_FIELDS) out[field] = [...(f[field] ?? [])]
  for (const field of NEGATION_FIELDS) out[field] = [...(f[field] ?? [])]
  out.fields = {}
  for (const [alias, arr] of Object.entries(f.fields ?? {})) {
    if (arr?.length) out.fields[alias] = [...arr]
  }
  return out
}

function sameMembers(a: readonly string[] | undefined, b: readonly string[] | undefined): boolean {
  const x = a ?? []
  const y = b ?? []
  if (x.length !== y.length) return false
  const ys = new Set(y)
  return x.every((v) => ys.has(v))
}

/**
 * GDK-479: view-default vs user-added. `q` is not a chip (the search box owns it).
 */
export function filtersMatchIgnoringQuery(a: ViewFilters, b: ViewFilters): boolean {
  for (const field of MULTI_FIELDS) {
    if (!sameMembers(a[field], b[field])) return false
  }
  for (const field of NEGATION_FIELDS) {
    if (!sameMembers(a[field], b[field])) return false
  }
  if (a.reopened !== b.reopened || a.unassigned !== b.unassigned || a.stale !== b.stale) return false
  if (a.mine !== b.mine || a.delegated !== b.delegated) return false
  for (const axis of RANGE_AXES) {
    if (a[`${axis}_from`] !== b[`${axis}_from`] || a[`${axis}_to`] !== b[`${axis}_to`]) return false
  }
  const aliases = new Set([...Object.keys(a.fields ?? {}), ...Object.keys(b.fields ?? {})])
  for (const alias of aliases) {
    if (!sameMembers(a.fields?.[alias], b.fields?.[alias])) return false
  }
  return true
}

/** The values of one axis to show beside a view that has `origin` there: the
 *  added ones while the view's own are all still in force, else everything that
 *  is (GDK-2223), because the view's name no longer says it. */
function axisOverlay(current: readonly string[] = [], origin: readonly string[] = []): string[] {
  const now = new Set(current)
  if (!origin.every((v) => now.has(v))) return [...current]
  const own = new Set(origin)
  return current.filter((v) => !own.has(v))
}

/**
 * What `current` says that the applied view's name does not. Used to render
 * user chips without duplicating the view's defaults. `q` is copied through so a
 * caller that also inspects the query does not have to merge it back.
 */
export function subtractFilters(current: ViewFilters, origin: ViewFilters): ViewFilters {
  const out = emptyFilters()
  out.q = current.q
  for (const field of MULTI_FIELDS) {
    if (field === 'keys') continue
    out[field] = axisOverlay(current[field], origin[field])
  }
  // Keys is one chip for the whole list, not a per-value chip.
  out.keys = sameMembers(current.keys, origin.keys) ? [] : [...current.keys]
  for (const field of NEGATION_FIELDS) {
    out[field] = axisOverlay(current[field], origin[field])
  }
  out.reopened = current.reopened && !origin.reopened
  out.unassigned = current.unassigned && !origin.unassigned
  out.stale = current.stale && !origin.stale
  out.mine = current.mine && !origin.mine
  out.delegated = current.delegated && !origin.delegated
  for (const axis of RANGE_AXES) {
    if (current[`${axis}_from`] === origin[`${axis}_from`] && current[`${axis}_to`] === origin[`${axis}_to`]) {
      continue
    }
    out[`${axis}_from`] = current[`${axis}_from`]
    out[`${axis}_to`] = current[`${axis}_to`]
  }
  for (const [alias, values] of Object.entries(current.fields ?? {})) {
    const extra = axisOverlay(values, origin.fields?.[alias])
    if (extra.length) out.fields[alias] = extra
  }
  return out
}

/* ── URL param key map (short keys keep URLs compact) ──
 *  Selected issue (?issue) and active view (?view) are not part of view serialization
 *  (owned by selection / sidebar respectively).
 */

const MULTI_KEY = {
  status_category: 'sc',
  status: 'st',
  assignee_email: 'as',
  reporter_email: 'rp',
  actor: 'ac',
  team_group: 'gr',
  labels: 'lb',
  priority: 'pr',
  severity: 'sv',
  issue_type: 'ty',
  components: 'co',
  fix_versions: 'fx',
  // The two sprint axes: the same keys internal/jql/hash.go writes (sid/sst),
  // so a view link made by the CLI opens here as the same view.
  sprint_ids: 'sid',
  sprint_state: 'sst',
  qa_run: 'qr',
  qa_suite: 'qs',
  qa_impact: 'qi',
  deploy_state: 'ds',
  jira_project: 'pj',
  source_project: 'spj',
  keys: 'ks',
  parent: 'pk',
  not_empty: 'ne',
} as const satisfies Record<MultiField, string>

/**
 * Negation twins serialize with an n-suffixed short key (pjn / spjn / stn …),
 * derived from the include key so the two cannot drift. view-config.test.ts
 * asserts all view param keys stay unique.
 */
export const NEGATION_KEY = Object.fromEntries(
  NEGATABLE_MULTI.map((f) => [`${f}_not`, `${MULTI_KEY[f]}n`]),
) as Record<NegationField, string>

/**
 * Discovered-field axes serialize as `f.<alias>` params. The alias is the
 * stable key discovery keeps across re-runs, so links survive re-discovery.
 */
export const DYN_FIELD_PREFIX = 'f.'

/** Every view-affecting param, dynamic axes included (`issue` is selection, not view). */
export function isViewParam(key: string): boolean {
  return key.startsWith(DYN_FIELD_PREFIX) || (VIEW_PARAM_KEYS as readonly string[]).includes(key)
}

type RangeBoundKey = `${RangeField}_from` | `${RangeField}_to`

export const RANGE_KEY = {
  created_from: 'cf',
  created_to: 'ct',
  updated_from: 'uf',
  updated_to: 'ut',
  due_from: 'df',
  due_to: 'dt',
  resolved_from: 'rf',
  resolved_to: 'rt',
} as const satisfies Record<RangeBoundKey, string>

const FLAG_KEY = 'fl' // Comma-joined flag list
const Q_KEY = 'q'
const GROUP_KEY = 'g'
const SORT_KEY = 's'
const DIR_KEY = 'd'
const COLS_KEY = 'cl' // Comma-joined column list. All off = 'none'
const LAYOUT_KEY = 'ly' // 'board'; omitted for the 'list' default
const COLS_NONE = 'none'

type StaticViewAlias =
  | typeof Q_KEY
  | (typeof MULTI_KEY)[keyof typeof MULTI_KEY]
  | (typeof NEGATION_KEY)[keyof typeof NEGATION_KEY]
  | (typeof RANGE_KEY)[keyof typeof RANGE_KEY]
  | typeof FLAG_KEY
  | typeof GROUP_KEY
  | typeof SORT_KEY
  | typeof DIR_KEY
  | typeof COLS_KEY
  | typeof LAYOUT_KEY

/** Every param key involved in view serialization (stable viewKey; fixed order). */
export const VIEW_PARAM_KEYS = [
  Q_KEY,
  ...Object.values(MULTI_KEY),
  ...Object.values(NEGATION_KEY),
  ...Object.values(RANGE_KEY),
  FLAG_KEY,
  GROUP_KEY,
  SORT_KEY,
  DIR_KEY,
  COLS_KEY,
  LAYOUT_KEY,
] as const satisfies readonly StaticViewAlias[]

export type ViewParamKey = (typeof VIEW_PARAM_KEYS)[number]

/* ── Parse: URLSearchParams → ViewConfig ── */

function splitList(v: string | null): string[] {
  if (!v) return []
  return v
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
}

export function parseView(params: URLSearchParams): { config: ViewConfig; keys: NormalizedKeys } {
  const f = emptyFilters()
  for (const field of MULTI_FIELDS) {
    // Disabled-feature fields stay off even from the URL (shared links must not revive dead filters).
    f[field] = fieldEnabled(field) ? splitList(params.get(MULTI_KEY[field])) : []
  }
  for (const field of NEGATION_FIELDS) {
    // Same disabled-feature rule as the include list — a negation param must
    // not revive a dead axis either. Unknown to legacy parsers: they simply
    // never read this key (measured; see view-config-negation.test.ts).
    f[field] = fieldEnabled(NEGATION_BASE[field]) ? splitList(params.get(NEGATION_KEY[field])) : []
  }
  const keys = normalizeKeys(f.keys)
  f.keys = keys.keys
  // Discovered-field axes: every `f.<alias>` param. Unknown aliases parse too —
  // a shared link may name a field this mirror simply has not discovered yet.
  for (const [key, raw] of params) {
    if (!key.startsWith(DYN_FIELD_PREFIX)) continue
    const alias = key.slice(DYN_FIELD_PREFIX.length)
    const values = splitList(raw)
    if (alias && values.length) f.fields[alias] = values
  }
  const flags = splitList(params.get(FLAG_KEY))
  f.reopened = flags.includes('reopened')
  f.unassigned = flags.includes('unassigned')
  f.stale = flags.includes('stale')
  f.mine = flags.includes('mine')
  f.delegated = flags.includes('delegated')
  f.created_from = params.get(RANGE_KEY.created_from)
  f.created_to = params.get(RANGE_KEY.created_to)
  f.updated_from = params.get(RANGE_KEY.updated_from)
  f.updated_to = params.get(RANGE_KEY.updated_to)
  f.due_from = params.get(RANGE_KEY.due_from)
  f.due_to = params.get(RANGE_KEY.due_to)
  f.resolved_from = params.get(RANGE_KEY.resolved_from)
  f.resolved_to = params.get(RANGE_KEY.resolved_to)
  f.q = params.get(Q_KEY) ?? ''

  const d = defaultDisplay()
  d.group_by = defaultGroupBy(f)
  const g = params.get(GROUP_KEY)
  if (g && isGroupBy(g)) d.group_by = g
  const s = params.get(SORT_KEY)
  if (s && isSortKey(s)) d.sort = s
  const dir = params.get(DIR_KEY)
  if (dir === 'asc' || dir === 'desc') d.dir = dir
  // Empty string (cl=) means "unset" → keep defaults: #viewKey re-serialization always
  // emits `cl=` for unset keys too. All-off is only the explicit sentinel 'none'.
  const cl = params.get(COLS_KEY)
  if (cl) d.columns = cl === COLS_NONE ? [] : orderColumns(splitList(cl))
  const ly = params.get(LAYOUT_KEY)
  if (ly && isLayout(ly)) d.layout = ly

  return { config: { filters: f, display: d }, keys }
}

export function parseConfig(params: URLSearchParams): ViewConfig {
  return parseView(params).config
}

/* Both guards read the owning arrays above — never a restated list (GDK-825). */
function isGroupBy(v: string): v is GroupBy {
  const hit = GROUP_BY_VALUES.find((g) => g === v)
  return hit !== undefined && groupByEnabled(hit)
}
function isLayout(v: string): v is Layout {
  return (LAYOUT_VALUES as readonly string[]).includes(v)
}
function isSortKey(v: string): v is SortKey {
  return (SORT_KEY_VALUES as readonly string[]).includes(v)
}

/* ── Serialize: ViewConfig → URL param delta ──
 *  Empty values become null so setParams drops the key (keeps URLs clean).
 */

export function configToParams(config: ViewConfig): Record<string, string | null> {
  const f = config.filters ?? emptyFilters()
  const d = config.display ?? defaultDisplay()
  const out: Record<string, string | null> = {}

  for (const field of MULTI_FIELDS) {
    const arr = f[field] ?? []
    out[MULTI_KEY[field]] = arr.length ? arr.join(',') : null
  }
  for (const field of NEGATION_FIELDS) {
    const arr = f[field] ?? []
    out[NEGATION_KEY[field]] = arr.length ? arr.join(',') : null
  }
  for (const [alias, arr] of Object.entries(f.fields ?? {})) {
    out[DYN_FIELD_PREFIX + alias] = arr.length ? arr.join(',') : null
  }
  const flags: string[] = []
  if (f.reopened) flags.push('reopened')
  if (f.unassigned) flags.push('unassigned')
  if (f.stale) flags.push('stale')
  if (f.mine) flags.push('mine')
  if (f.delegated) flags.push('delegated')
  out[FLAG_KEY] = flags.length ? flags.join(',') : null

  out[RANGE_KEY.created_from] = f.created_from || null
  out[RANGE_KEY.created_to] = f.created_to || null
  out[RANGE_KEY.updated_from] = f.updated_from || null
  out[RANGE_KEY.updated_to] = f.updated_to || null
  out[RANGE_KEY.due_from] = f.due_from || null
  out[RANGE_KEY.due_to] = f.due_to || null
  out[RANGE_KEY.resolved_from] = f.resolved_from || null
  out[RANGE_KEY.resolved_to] = f.resolved_to || null
  out[Q_KEY] = f.q ? f.q : null

  // Omit g when it matches the contextual default (status_category normally;
  // none on a keys view). Explicit g=status_category on a keys view must
  // serialize or parseConfig would flatten it again.
  out[GROUP_KEY] = d.group_by !== defaultGroupBy(f) ? d.group_by : null
  out[SORT_KEY] = d.sort !== DEFAULT_SORT ? d.sort : null
  out[DIR_KEY] = d.dir !== DEFAULT_DIR ? d.dir : null

  // Columns: omit when default (clean URL); all-off preserved as 'none'.
  // A Jira-imported view may omit columns; treat that as the catalog default.
  const cols = d.columns ?? defaultColumns()
  const def = defaultColumns()
  const colsEqDefault = cols.length === def.length && cols.every((c, i) => c === def[i])
  out[COLS_KEY] = colsEqDefault ? null : cols.length ? cols.join(',') : COLS_NONE

  // 'list' is the default reading, so only 'board' earns a param.
  out[LAYOUT_KEY] = (d.layout ?? 'list') === 'list' ? null : d.layout

  return out
}

/* ── Filter application helpers ── */

export type { StatusCategory }

/**
 * Times a category decision ran with an empty status_category.
 * Integer increment only — no per-row log. Read from the console or a test.
 */
let missingStatusCategoryCount = 0

export function missingStatusCategorySeen(): number {
  return missingStatusCategoryCount
}

/**
 * Times a priority filter matched by display name rather than by id.
 * Integer increment only — no per-row log. Read from the console or a test.
 */
let priorityNameFallbackCount = 0

export function priorityNameFallbackSeen(): number {
  return priorityNameFallbackCount
}

/**
 * Times effectiveCategory took the unknown-key fallback (non-empty, not a
 * trusted key or folded alias). Integer increment only — no per-row log.
 */
let categoryFallbackCount = 0

export function categoryFallbackSeen(): number {
  return categoryFallbackCount
}

/**
 * Filter token match: id first, display name only as a fallback for legacy
 * saved views that still store a localized name. Empty `selected` is no
 * constraint (same as the other multi-value axes).
 *
 * `notePriorityFallback` is the cheap signal for the priority axis: a
 * silently-empty filter used to be the only symptom when priority_id was
 * missing. Status/type leave it off.
 */
export function matchesIdFirst(
  selected: string[],
  id: string | null | undefined,
  name: string | null | undefined,
  notePriorityFallback = false,
): boolean {
  if (selected.length === 0) return true
  const idv = (id ?? '').trim()
  if (idv && selected.includes(idv)) return true
  const namev = name ?? ''
  if (namev && selected.includes(namev)) {
    if (notePriorityFallback) priorityNameFallbackCount++
    if (import.meta.env?.DEV && idv) {
      console.debug('[filter] name fallback', { id: idv, name: namev })
    }
    return true
  }
  return false
}

/**
 * Multi-value match with a negation twin (GDK-438): the include list narrows
 * first, the exclude list subtracts after — intersection minus difference, so
 * a value in both lists is excluded (exclude wins). Empty lists are no
 * constraint, same as the include-only axes. `value` is the row's single
 * token for the axis ('' when the row has none: excluded by nothing, and
 * still kept out by a non-empty include list, matching the pre-negation
 * include behavior).
 */
export function matchesMulti(include: string[], exclude: string[], value: string): boolean {
  if (include.length && !include.includes(value)) return false
  if (exclude.length && exclude.includes(value)) return false
  return true
}

/**
 * Sort key for priority_rank. The wire sends 0 for unset (not null); 0 must
 * sort as the lowest priority, never as more urgent than Highest (usually 1).
 */
export function prioritySortRank(rank: number | null | undefined): number {
  if (rank == null || rank === 0) return Number.POSITIVE_INFINITY
  return rank
}

/**
 * The category of a row, a raw key, or nothing. The fold itself is
 * status-category.ts's (GDK-2042): the alias table and the 'new'
 * unknown-key answer live there, shared with the grouper and the phone, so
 * a row cannot bucket differently per surface. What stays here is the
 * input coercion — an issue, a raw key, or null, so the list, the
 * transition control, and transition to_category strings share one
 * decision — and the two counters: empty key raises
 * missingStatusCategoryCount, non-empty unknown key categoryFallbackCount.
 * Never a status display name.
 */
export function effectiveCategory(issueOrCat: IssueLite | string | null | undefined): StatusCategory {
  const raw =
    typeof issueOrCat === 'string' || issueOrCat == null
      ? (issueOrCat ?? '')
      : (issueOrCat.status_category ?? '')
  const cat = knownCategory(raw)
  if (cat === null) {
    if (raw === '') missingStatusCategoryCount++
    else categoryFallbackCount++
  }
  return cat ?? 'new'
}

/**
 * Issue deploy stage. Missing deploy_status (older server) or empty object → 'none'.
 *  (Same meaning as backend precompute — front only derives.)
 *
 * The reopen verdict is deliberately not here anymore (GDK-1753): the server
 * attaches is_reopen to each history row, from internal/store's
 * ReopenTransition — the same function behind reopen_count and the feed's
 * reopened events. A web-side rule was a second owner that could disagree.
 */
export function deployStateOf(issue: IssueLite): DeployState {
  return issue.deploy_status?.state ?? 'none'
}

/** Which clock a row's age reads: since work started, since the current
 *  status began, or nothing known. */
export type AgeBasis = 'started' | 'status' | 'none'

/**
 * Work item age (THEORY.md T4; flow canon: age counts from the moment work
 * started, one running clock — not from the last status change). Basis, in
 * order: `started_at` (v43 — first entry into progress, or creation for an
 * issue born in progress); `status_changed_at` when the issue has not started
 * or the origin supplies no history (Linear); `updated_at` as the last
 * resort. 0 / 'none' when nothing is known — no evidence, so never stale.
 *
 * 2026-09-07: this replaced statusAgeHours (current-status age). On a
 * multi-stage workflow (In Progress → Review → QA) the status clock reset at
 * every hand-off, so an issue eleven days underway read as one day old the
 * morning after it moved to review — and the learned threshold it is compared
 * against (p85 of started→resolved) never measured status time at all.
 */
export function workAge(issue: IssueLite): { hours: number; basis: AgeBasis } {
  const pick: Array<[string | null | undefined, AgeBasis]> = [
    [issue.started_at, 'started'],
    [issue.status_changed_at, 'status'],
    [issue.updated_at, 'status'],
  ]
  for (const [iso, basis] of pick) {
    if (!iso) continue
    const t = Date.parse(iso)
    if (Number.isFinite(t)) return { hours: Math.max(0, (Date.now() - t) / 3_600_000), basis }
  }
  return { hours: 0, basis: 'none' }
}

/** workAge's hours alone, for callers that only compare. */
export function workAgeHours(issue: IssueLite): number {
  return workAge(issue).hours
}

/** Stale check: not done + work item age exceeds the effective threshold
 * (staleThresholdHoursEffective). */
export function isStale(issue: IssueLite): boolean {
  if (effectiveCategory(issue) === 'done') return false
  return workAgeHours(issue) > staleThresholdHoursEffective()
}

/* ── learned stale threshold (flow) ──
 *
 * The effective threshold has exactly one owner, here. Precedence:
 *   1. the workspace's learned flow — p85 cycle time, sent by the server
 *      only when no threshold is set and at least CycleP85MinSamples
 *      (eleven) finished, never-reopened issues vouch for it;
 *   2. the explicit staleThresholdHours setting;
 *   3. 72 (config.ts DEFAULTS fills the same value for a missing field).
 *
 * The order of 1 and 2 is deliberate and rests on a server contract: the
 * client cannot tell an unset setting from an explicit 72 (webConfig
 * normalizes unset → default on the wire), so the server — which reads the
 * raw config — suppresses flow whenever a threshold is explicitly set. A
 * flow that arrives therefore implies "no setting"; a setting that is
 * positive when no flow arrived is the operator's escape hatch (UX §4).
 *
 * The flow value reaches this module by registration, not import:
 * view-config must stay importable from the runes-free vitest unit project,
 * so the store (which is .svelte.ts) calls setStaleFlowSource at module
 * scope. Reading the $state proxy inside the registered closure is tracked
 * the same as a direct read — the derived values that call
 * staleThresholdHoursEffective stay reactive.
 */

/** Reads the current learned flow, or null when there is none. */
type StaleFlowSource = () => FlowSummary | null
let staleFlowSource: StaleFlowSource = () => null
/** Registers the flow source. The issues store calls this at module scope. */
export function setStaleFlowSource(fn: StaleFlowSource): void {
  staleFlowSource = fn
}

/** Mirrors store.CycleP85MinSamples — the same bar the server applies
 *  before sending flow, re-checked here so a mocked or stale payload with a
 *  thin sample cannot lower the threshold on its own. Eleven because
 *  nearest-rank p85 is the maximum observation at n ≤ 6; the reason lives in
 *  full beside the Go constant. */
const FLOW_MIN_SAMPLES = 11

function effectiveStaleThreshold(): { hours: number; learned: boolean } {
  const flow = staleFlowSource()
  if (flow && flow.samples >= FLOW_MIN_SAMPLES && flow.cycle_p85_hours > 0) {
    return { hours: flow.cycle_p85_hours, learned: true }
  }
  return { hours: config().staleThresholdHours, learned: false }
}

/** The stale threshold in force right now: the learned p85 when the
 *  workspace has one, else the setting (whose default is 72). The single
 *  owner — isStale and the band ratios both call this, never a second copy. */
export function staleThresholdHoursEffective(): number {
  return effectiveStaleThreshold().hours
}

/** Whether the effective threshold was learned from the workspace rather
 *  than set or defaulted — the hover title names the rule only when true. */
export function staleThresholdLearned(): boolean {
  return effectiveStaleThreshold().learned
}

/** How many finished issues the learned threshold stands on — the hover
 *  title carries it beside the number, because a percentile without its
 *  sample size is a claim without its basis (G7). Zero when the threshold
 *  was not learned; the title only asks for it when it was. */
export function staleThresholdSamples(): number {
  const flow = staleFlowSource()
  return effectiveStaleThreshold().learned && flow ? flow.samples : 0
}

/**
 * The band weights a stale mark carries (GDK-1336 ratios, GDK-1571 single
 * owner): quiet through 2× the threshold in force, mid through 4×, loud
 * beyond. Pure arithmetic on given hours, so the boundary cases — exactly
 * 2×, exactly 4× — are unit-pinned without a clock, and the e2e computes
 * its expectation by calling this rather than re-writing the ratios (the
 * second copy is what left the edges asserted by nobody). null when the
 * row is not stale; a non-positive threshold cannot grade anything, so
 * everything stale is loud (the pre-extraction behaviour).
 */
export function staleBandFor(
  stale: boolean,
  ageHours: number,
  thresholdHours: number,
): 'quiet' | 'mid' | 'loud' | null {
  if (!stale) return null
  if (!(thresholdHours > 0)) return 'loud'
  const ratio = ageHours / thresholdHours
  if (ratio <= 2) return 'quiet'
  if (ratio <= 4) return 'mid'
  return 'loud'
}

/** Whether any filter is active (for save-view button). Callers decide whether to exclude q. */
export function hasAnyFilter(f: ViewFilters): boolean {
  for (const field of MULTI_FIELDS) if (f[field].length) return true
  // `?? []` — callers can pass partial filters from saved views that predate
  // the negation keys.
  for (const field of NEGATION_FIELDS) if ((f[field] ?? []).length) return true
  for (const alias in f.fields) if (f.fields[alias].length) return true
  if (f.reopened || f.unassigned || f.stale || f.mine || f.delegated) return true
  if (
    f.created_from ||
    f.created_to ||
    f.updated_from ||
    f.updated_to ||
    f.due_from ||
    f.due_to ||
    f.resolved_from ||
    f.resolved_to
  )
    return true
  if (f.q.trim()) return true
  return false
}
