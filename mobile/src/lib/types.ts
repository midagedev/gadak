// Wire shapes the companion reads. Field names are the server's
// (internal/server/read.go, internal/store/read.go) — a subset: the phone
// only parses what it paints. Adding fields is safe, renaming is not.
//
// GDK-1132: every shape a web client also parses is OWNED by
// web/src/lib/types.ts, reached for as `import type` (erased at build — the
// same mechanism ViewFilters below proved). The phone's subset is a Pick of
// the owner, so a field's type and optionality cannot drift between the two
// clients again: they are read off the one owner at compile time, and a
// rename on the desk breaks `npm run check` here instead of lying quietly.
// The measured drift this replaced: the phone promised `status_id: string`
// where the wire omits the field on older cached rows, and
// `priority_rank: number` where the owner says `number | null`.

/**
 * The desktop's saved-view schema, imported as a type so there is exactly one
 * definition of what a stored view means (web/src/lib/view-config.ts). This is
 * an `import type`: it is erased at build time, so the phone bundle does not
 * pull in the desktop's config/feature-flag modules.
 */
export type { ViewConfig, ViewFilters } from '../../../web/src/lib/view-config'

/**
 * Shared wire shapes, all type-only from the desktop's definition:
 * AdfNode / DetailAttachment (GDK-1497) — one meaning of "a description
 * document" and "an attachment row", rendered by the same renderer
 * (web/src/lib/adf.ts); FlowSummary / HistoryEntry (GDK-1495) — the learned
 * flow the stale threshold reads, and one changelog entry the resume card
 * counts. The `Web*` aliases feed the Picks below (GDK-1132).
 */
import type {
  AdfNode,
  DetailAttachment,
  FlowSummary,
  HistoryEntry,
  BootstrapResponse as WebBootstrapResponse,
  DeltaResponse as WebDeltaResponse,
  DetailComment as WebDetailComment,
  DetailResponse as WebDetailResponse,
  IssueLite as WebIssueLite,
  LinkedIssue as WebLinkedIssue,
  PageComment as WebPageComment,
  PageDetail as WebPageDetail,
  PageLite as WebPageLite,
  PagesResponse as WebPagesResponse,
  SavedView as WebSavedView,
  SearchMatch as WebSearchMatch,
  SearchResponse as WebSearchResponse,
  SourceView as WebSourceView,
  JiraCredential as WebJiraCredential,
  UploadedAttachment as WebUploadedAttachment,
  AttachmentUploadResponse as WebAttachmentUploadResponse,
} from '../../../web/src/lib/types'
export type { AdfNode, DetailAttachment, FlowSummary, HistoryEntry }

/**
 * The wire row (bootstrap, delta, write answers) — the fields the phone
 * paints, with the owner's optionality: `status_id`, `issue_type_id`,
 * `priority_id` and `assignee_id` are optional because older cached rows
 * omit them, and `priority_rank` is `number | null` (null = unranked,
 * sort last). Field semantics live on the owner; the two the phone reads
 * hardest are `status_category` (the only status axis logic may key on) and
 * `reporter_id`/`reporter_email` (the delegation ledger's half of
 * person-match, GDK-1495 ④ — id first, email the fallback). `url` is the
 * origin's own page for the row (items.url), read only by the share
 * (GDK-877) and only when absolute.
 */
export type IssueLite = Pick<
  WebIssueLite,
  | 'issue_key'
  | 'summary'
  | 'project_key'
  | 'issue_type'
  | 'issue_type_id'
  | 'status'
  | 'status_id'
  | 'status_category'
  | 'priority'
  | 'priority_id'
  | 'priority_rank'
  | 'assignee'
  | 'assignee_id'
  | 'assignee_email'
  | 'reporter'
  | 'reporter_id'
  | 'reporter_email'
  | 'created_at'
  | 'updated_at'
  | 'comment_count'
  | 'reopen_count'
  | 'duedate'
  | 'started_at'
  | 'status_changed_at'
  | 'url'
  | 'sprint_id'
  | 'sprint_name'
  | 'sprint_state'
  // The Fields section's system half (GDK-1870). All five have ridden the
  // bootstrap payload since v0.1 and the phone simply did not read them.
  // Non-optional on the owner, so the annotation over the serve's golden
  // pins them; a snapshot an older phone cached still predates them, which
  // is why lib/fields.ts coalesces every one of them before it reads.
  | 'labels'
  | 'components'
  | 'fix_versions'
  | 'parent_key'
  | 'epic_key'
  // GDK-1871: the tree rank, the one axis that says whether this row may
  // take a child. The server writes it on every row (internal/store/read.go
  // :49 — epic 1, standard 0, sub-task −1) and never omits it; the owner
  // still declares it optional because a row an older phone cached predates
  // it, so every read coalesces.
  | 'hierarchy_level'
>

/**
 * One discovered custom field (GDK-1870) — the owner's shape as-is. `alias`
 * is the top-level key the issue row carries the value under (the server
 * spreads them, they are not nested under a `custom` object); `label` is the
 * Jira display name in the account's language, used as the row label when
 * the shared catalog has no word of its own for the alias.
 */
export type { FieldSpec } from '../../../web/src/lib/types'

/**
 * GET `issues/sprints/` (GDK-1656) — the owner's rows as-is (GDK-1867). The
 * phone reads `id`, `state`, `end_at`, `name`, `goal`; the server-side
 * counts ride along but the sprint line counts the snapshot it holds
 * instead, so the line and the list under it cannot disagree.
 */
export type { SprintRow, SprintsResponse } from '../../../web/src/lib/types'

export interface Me {
  email: string | null
  account_id: string | null
  name: string | null
}

/**
 * GET `bootstrap/` — the five fields the phone drinks. `field_specs` is the
 * site's discovered custom fields (GDK-1870), absent on older serves and on
 * a site with none — either way the Fields section falls back to the system
 * rows it can always derive. `flow` is the learned
 * stale threshold (p85 cycle time), sent only when the workspace has a
 * distribution to learn from and no threshold is set — the server owns that
 * precedence; absent → the row age falls back to the shared default
 * (GDK-1495 ②). The session-strip boundary is not one of these: it rides
 * the X-Gadak-Session-Boundary response header, surfaced by lib/api as
 * `sessionBoundary` (the 0.21 body field is gone since 0.22, GDK-1548).
 * `issues` is re-typed to the narrowed row above — a Pick keeps the owner's
 * array element whole, and the phone's literals are narrower than that.
 */
export type BootstrapResponse = Pick<
  WebBootstrapResponse,
  'server_time' | 'sync_version' | 'flow' | 'field_specs' | 'members_version'
> & {
  issues: IssueLite[]
}

/** What changed since a `server_time`, for a phone that holds the rest. */
export type DeltaResponse = Pick<
  WebDeltaResponse,
  'server_time' | 'deleted_keys' | 'total' | 'flow' | 'field_specs' | 'members_version'
> & {
  upserted: IssueLite[]
}

/** One comment under an issue — `raw_body` is the ADF (GDK-1497), always
 *  present as an object or null; `body` is the plain-text fallback. */
export type DetailComment = Pick<
  WebDetailComment,
  'comment_id' | 'author' | 'created_at' | 'raw_body' | 'body'
> &
  Partial<Pick<WebDetailComment, 'author_email' | 'author_account_id'>>

/** One linked issue — the owner's shape as-is: the far side's chip rides
 *  `status_category`, empty when the target is outside the mirror. */
export type LinkedIssue = WebLinkedIssue

/**
 * GET `<key>/detail/` — the phone's slice. `description_md` is the format
 * the editor writes back (GDK-1497 A2; older serves predate it and the
 * editor falls back to `description_text`); `attachments` resolve the ADF's
 * media nodes; `history` is what the resume card counts (GDK-1495 ③); the
 * two visit fields are the serve's local.db person reads — absent, never
 * zero, when the issue was never opened in an app, and on a phone-only
 * workspace both stay absent so no card renders. `comments` is re-typed to
 * the narrowed row above, for the same reason as bootstrap's `issues`.
 */
export type DetailResponse = Pick<
  WebDetailResponse,
  | 'issue_key'
  | 'description_adf'
  | 'description_md'
  | 'description_text'
  | 'attachments'
  | 'last_visited_at'
  | 'previous_visit_at'
> & {
  comments: DetailComment[]
  linked_issues: LinkedIssue[]
  history: HistoryEntry[]
}

export interface TransitionDoc {
  id: string
  name: string
  to_status: string
  to_id: string
  /** new | inprogress | done */
  to_category: string
  /** Required screen fields; when present the phone refuses (desktop job). */
  fields?: { id: string; name: string }[]
}

/** Which FTS column a search hit came from — `title`, `body`, or `comment`
 *  (title wins over body over comment when more than one column hits). */
export type SearchMatch = WebSearchMatch

export type SearchResponse = WebSearchResponse

/* ── GET issues/pages/ (internal/store/read.go PageLite / PageDetail) ── */

/** One mirrored wiki page, without body — the owner's shape as-is. Picker
 *  rows and search hits use this. */
export type PageLite = WebPageLite

/** One comment on a mirrored page — `body_adf` the ADF (GDK-1497),
 *  `body_text` the plain-text fallback. Pages have no comment ids. */
export type PageComment = WebPageComment

/** GET `pages/{key}/` — PageLite plus the flattened body and comments. */
export type PageDetail = WebPageDetail

export type PagesResponse = WebPagesResponse

/* ── GET issues/views/ (internal/server/personal.go handleGetViews) ── */

/**
 * A stored config as it arrives on the wire: the desktop writes a full
 * ViewConfig, but older rows (and hand-written ones) may be missing axes, so
 * every field is optional here and the filter code treats absent as empty.
 */
export interface ViewConfigDoc {
  filters?: Partial<import('../../../web/src/lib/view-config').ViewFilters>
  /**
   * Grouping and sort. The phone reads `sort`/`dir` and hands them to the
   * desk's own comparator (GDK-1992); grouping is still the phone's priority
   * sections (GDK-1993). Typed as the owner's partial so a reader can see
   * which two keys are read — the values are still validated at the boundary
   * (`orderOf` in domain.ts), because this is a wire document.
   */
  display?: Partial<import('../../../web/src/lib/view-config').ViewDisplay>
}

/**
 * The wire forms of the two view rows, parameterized off the desktop's
 * generics (GDK-1132): the phone's only real difference from SavedView /
 * SourceView is `config`, which on the wire is the opaque doc above (or
 * null), not the parsed ViewConfig the desk holds after loading.
 */
export type SavedViewDoc = WebSavedView<ViewConfigDoc | null>
export type SourceViewDoc = WebSourceView<ViewConfigDoc | null>

/** GET `issues/views/` — the serve always carries both lists. */
export interface ViewsResponse {
  views: SavedViewDoc[]
  source: SourceViewDoc[]
}

/** Pairing metadata — never the token (that lives in the Keychain). */
export interface PairMeta {
  endpoint: string
  label: string
  expires_at: string
}

/**
 * GET `credential/` (GDK-952) — the writability verdict's whole surface.
 * The owner carries more (email, token hint); the phone Picks `configured`
 * alone, the same bit the serve's own 409 credential_required gate keys on.
 * Nothing else in that doc is the phone's business.
 */
export type CredentialDoc = Pick<WebJiraCredential, 'configured'>

/**
 * GET `viewer/` (GDK-1966) — who the serve says is reading, when the page
 * arrived through tailscale serve. `login`/`name` are that Tailscale
 * account's; `none` covers every other arrival (a direct connection, a
 * serve older than the route, a probe that never answered) and all three
 * read the same on the screen: the no-viewer sentence.
 */
export interface ViewerDoc {
  login: string | null
  name: string | null
  source: 'tailscale' | 'none'
}

/**
 * One row of the visit ledger (GDK-875) — GET
 * `issues/history/visited/?kind=issue` answers `{items, truncated}`, one row
 * per key at its newest visit, newest first (the serve folds and caps the
 * raw visits itself). The phone drops `kind` (it asked for issues) and
 * `truncated` (the plate caps at 5 long before the cap matters). `viewed_at`
 * is null on a serve whose local.db has a key but no stamp for it — the row
 * still claims its place in the order.
 */
export interface VisitedRow {
  key: string
  viewed_at: string | null
}

/* ── Writes (internal/server/write.go) — the subset the phone sends ── */

/** One site priority (GET `<key>/priorities/`). Names follow the account language. */
export interface PriorityDoc {
  id: string
  name: string
}

export interface PrioritiesResponse {
  priorities: PriorityDoc[]
}

/** One assignee candidate (GET `<key>/users/?q=`). */
export interface UserDoc {
  account_id: string
  display_name: string
  email: string | null
  avatar_url: string | null
  active: boolean
}

export interface UsersResponse {
  users: UserDoc[]
}

/** GET create-meta/ — projects whose issue types the phone may file under. */
export interface CreateMetaProject {
  key: string
  name: string
  /** The phone never asks for a type (the server resolves the default), so
   *  this only tells whether a project offers any non-subtask type at all. */
  issue_types: Array<{ id: string; name: string; subtask?: boolean }>
}

export interface CreateMetaResponse {
  projects: CreateMetaProject[]
}

/** POST create/ payload — summary required, everything else optional. */
export interface CreateIssuePayload {
  project_key?: string
  issue_type?: string
  summary: string
  description_text?: string
  /**
   * GDK-1871. `parent` files the new row under an existing one. The server
   * resolves the issue TYPE from `issue_type`/the project default
   * independently of this field, so a parent that is not an epic would ask
   * Jira for a standard-type-with-parent, which it refuses — the phone
   * therefore offers this only from a `hierarchy_level === 1` row.
   */
  parent?: string
  labels?: string[]
  /** `YYYY-MM-DD`; the server rejects any other spelling. */
  duedate?: string
}

/** Every PUT/POST write answers with the issue as the origin now holds it. */
export interface IssueWriteResponse {
  issue: IssueLite
  /** Preserved nodes the save dropped (the phone does not warn yet). */
  dropped?: string[]
}

/** `description_md` is the text as the server now presents it, the next
 *  save's `base`: its spelling can differ from what was typed. Absent from an
 *  older server. */
export interface DescriptionWriteResponse extends IssueWriteResponse {
  description_md?: string
}

/** POST `<key>/comment/`: the comment as it was filed, beside the row. */
export interface CommentWriteResponse extends IssueWriteResponse {
  comment?: Omit<DetailComment, 'raw_body'> & Partial<Pick<DetailComment, 'raw_body'>>
}

/** The four pick sheets' fields (GDK-1964): the word a landed save's toast
 *  names, resolved through the shared fieldLabel(). */
export type WriteField = 'assignee' | 'priority' | 'labels' | 'due'

/**
 * One row of the POST `<key>/attachments/` answer (internal/server/write.go
 * :713-722), and the envelope it arrives in (write.go:725). Folded here from
 * lib/attach.ts, which declared them locally while this file belonged to the
 * GDK-1871 round; attach.ts re-exports them so its own callers are unchanged.
 *
 * The row is the desk's own shape, aliased rather than re-typed (GDK-1132) —
 * a rename on the desk breaks `npm run check` here instead of drifting. Two
 * fields carry a phone-side rule the alias cannot state:
 *  - `media_id` is always '' from this server. It is in the shape for the
 *    desk's Jira-media embeds, and nothing on the phone may key on it.
 *  - `content_url` is a path under API_V1; attachmentPath() in lib/attach.ts
 *    is the one place that turns it into something requestBlob can dial.
 */
export type UploadedAttachment = WebUploadedAttachment

/**
 * `origin` is the write-origin label the serve logs alongside the upload.
 * The desk's twin omits it because the desk never reads it, so this is an
 * extension of the owner rather than a second declaration of it.
 */
export interface AttachmentUploadResponse extends WebAttachmentUploadResponse {
  origin: string
}
