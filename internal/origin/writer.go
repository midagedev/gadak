package origin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

// Writer is the write surface of an origin: the verbs every origin implements
// and the server and CLI call when writing through. Jira (connected) and
// built-in (issuetap speaks the Jira API) satisfy it via jiraWriter
// wrapping *jira.Client; a Linear adapter implements the same verbs over
// GraphQL (GDK-358). The method vocabulary is Jira-shaped (EditMeta,
// Transitions) so existing callers keep working; the types are origin DTOs
// (GDK-665), not internal/jira names.
//
// Capability negotiation stays EditMeta/CreateMeta: an origin that cannot
// edit a field omits it there, and the existing UI already turns fields on
// and off from that answer. An unsupported verb returns an honest error,
// never a silent no-op.
//
// Optional faces (VersionCatalog, IssueLinker, CreateFieldCatalog, MediaRef)
// are not part of Writer. Callers type-assert via As*; a missing face
// returns the matching ErrNo* string, never a silent no-op (GDK-641).
type Writer interface {
	CreateMeta(ctx context.Context, projects []string) ([]CreateMetaProject, error)
	CreateIssue(ctx context.Context, fields map[string]any) (string, error)
	EditMeta(ctx context.Context, key string) (map[string]FieldMeta, error)
	UpdateFields(ctx context.Context, key string, fields map[string]any) error
	EditIssue(ctx context.Context, key string, fields, update map[string]any) error
	Transitions(ctx context.Context, key string) ([]Transition, error)
	Transition(ctx context.Context, key, transitionID string, fields map[string]any, comment json.RawMessage) error
	AddComment(ctx context.Context, key string, adf json.RawMessage, visibility *CommentVisibility, internal bool) (Comment, error)
	SetAssignee(ctx context.Context, key, accountID string) error
	SearchUsers(ctx context.Context, query string) ([]User, error)
	PriorityCatalog(ctx context.Context) ([]NamedID, error)
	Upload(ctx context.Context, key, filename string, file io.Reader) ([]Attachment, error)
}

// VersionCatalog is GET /rest/api/3/project/{key}/versions. Linear has no
// counterpart (GDK-516): AsVersionCatalog returns ErrNoVersionCatalog.
//
// CreatesVersionsByName is the issuetap mint-by-name capability (GDK-678):
// a fixVersions add {"name": token} creates the version when it is missing
// from the catalog. Cloud Jira is false — unknown names 400, and creating a
// version is a separate project-admin permission. Same shape as
// sync.OSNotifier.Supported: a boolean on the face that already owns the
// verb, not a workspace-kind string.
type VersionCatalog interface {
	ProjectVersions(ctx context.Context, projectKey string) ([]Version, error)
	CreatesVersionsByName() bool
}

// IssueLinker is GET /rest/api/3/issueLinkType plus POST /rest/api/3/issueLink.
// Names and inward/outward descriptions can be renamed; writes send the id.
// Linear has relations but no counterpart in this adapter yet (GDK-19):
// AsIssueLinker returns ErrNoIssueLinks.
type IssueLinker interface {
	IssueLinkTypes(ctx context.Context) ([]IssueLinkType, error)
	LinkIssues(ctx context.Context, typeID, outwardKey, inwardKey string) error
	// IssueLinks is the live projection with link ids (the mirror carries
	// none), and DeleteIssueLink takes one of those ids back (GDK-1205).
	IssueLinks(ctx context.Context, key string) ([]IssueLink, error)
	DeleteIssueLink(ctx context.Context, id string) error
}

// CommentEditor is PUT/DELETE /rest/api/3/issue/{key}/comment/{id} — the
// edit-side sibling of Writer.AddComment (GDK-1647). body is what a post
// sends (the caller routes through BodyValue), so an edit and a create on
// the same origin speak the same dialect. Jira Cloud, Jira Server and the
// built-in tracker implement it via jiraWriter; Linear over GraphQL. A
// wrapper that hides the face (the actor trailer) forwards it in trailer.go
// — without the forwarder every workspace with a resolved actor would read
// as "this origin cannot do that" while the unit tests stayed green.
type CommentEditor interface {
	UpdateComment(ctx context.Context, key, id string, body json.RawMessage) (Comment, error)
	DeleteComment(ctx context.Context, key, id string) error
}

// CreateFieldCatalog is what this project+type requires and accepts at create
// time — the create-side sibling of EditMeta (GDK-254). An origin that
// cannot answer is missing the face; callers degrade, they do not block.
// Linear: AsCreateFieldCatalog returns ErrNoCreateFields.
type CreateFieldCatalog interface {
	CreateFields(ctx context.Context, projectIDOrKey, issueTypeID string) ([]CreateFieldMeta, error)
}

// MediaRef resolves an attachment id to the media UUID Jira needs in an ADF
// comment node plus the filename. Linear has no counterpart; AsMediaRef
// returns ErrNoMediaRef and the comment path already degrades on that error.
type MediaRef interface {
	MediaRef(ctx context.Context, attachmentID string) (mediaID, filename string, err error)
}

// IssueAssigneeReader is the preflight read of the assign write (GDK-2063):
// the issue's current assignee on the origin, one read. `gadak assign`
// compares it with the mirror's issues.assignee_id before writing — a
// mismatch means the origin moved since the mirror last saw the issue, and
// replacing that assignee silently is the stale-overwrite defect. nil is
// "unassigned". Jira Cloud, Jira Server and the built-in tracker answer via
// jiraWriter (GET /issue/{key}?fields=status,assignee, the same read
// claim's Cloud fallback judges); Linear via linearWriter (one issue(id:)
// fetch). An origin that cannot answer does not implement the face, and the
// caller treats that like a failed read — it says so, never writes blind.
type IssueAssigneeReader interface {
	IssueAssignee(ctx context.Context, key string) (*User, error)
}

// ErrNoIssueAssigneeRead is the face-miss refusal for AsIssueAssigneeReader.
// The assign write surfaces it as a failed read (GDK-2063): refuse and name
// the limitation, or --force.
var ErrNoIssueAssigneeRead = unsupported("this origin cannot read one issue's current assignee")

// AsIssueAssigneeReader returns w as IssueAssigneeReader, walking wrappers
// (the actor trailer), or ErrNoIssueAssigneeRead.
func AsIssueAssigneeReader(w Writer) (IssueAssigneeReader, error) {
	r, ok := capability[IssueAssigneeReader](w)
	if !ok {
		return nil, ErrNoIssueAssigneeRead
	}
	return r, nil
}

// These strings were the linearWriter stubs' Error() values. Callers that
// type-assert a missing face must return the same text (GDK-641).
//
// ErrUnsupported is the cause of that whole class: a permanent "this origin
// cannot do that", distinct from a transport failure. failJira branches on
// it. The four ErrNo* wrap it so errors.Is(err, ErrUnsupported) is true
// while errors.Is(err, ErrNoIssueLinks) (and the other three) keep matching
// and Error() stays the original sentence (GDK-685).
var (
	ErrUnsupported      = errors.New("this origin does not support that")
	ErrNoVersionCatalog = unsupported("linear: project versions are not supported on this origin")
	ErrNoIssueLinks     = unsupported("linear: issue links are not supported on this origin")
	ErrNoCreateFields   = unsupported("linear: create-time field metadata is not supported on this origin")
	ErrNoMediaRef       = unsupported("linear: inline comment media is not supported; the file is attached to the issue")
	ErrNoRemoteLinks    = unsupported("this origin does not support remote issue links — they need a built-in or paired workspace")
	// ErrNoCommentEdit is origin-neutral: both origins this tree ships
	// implement the face, so the miss is a wrapper that does not forward it
	// or a future origin — the sentence must not blame Linear or Jira.
	ErrNoCommentEdit = unsupported("this origin does not support comment edit or delete")
)

// unsupportedError is a capability refusal whose Error() is the origin's
// sentence and whose cause is ErrUnsupported. fmt.Errorf("%w: …",
// ErrUnsupported) would prefix the sentinel's text onto the sentence;
// this type keeps Error() verbatim so existing errors.Is(err, ErrNo*)
// and string matches stay true (GDK-685).
type unsupportedError struct {
	msg string
}

func (e *unsupportedError) Error() string { return e.msg }
func (e *unsupportedError) Unwrap() error { return ErrUnsupported }

func unsupported(msg string) error {
	return &unsupportedError{msg: msg}
}

func unsupportedf(format string, args ...any) error {
	return unsupported(fmt.Sprintf(format, args...))
}

// ErrNoIssueTypes is the edit --type refusal (GDK-962): Linear has no issue
// types, so asking to change one is refused, never silently dropped — the
// same class as create --type being dropped before GDK-741. The CLI refuses
// before fetching any catalog (a Linear type catalog cannot exist), and
// linearWriter.UpdateFields refuses the issuetype field itself so any other
// surface sending it inherits the same sentence.
var ErrNoIssueTypes = unsupported("linear: this origin has no issue types")

// AsVersionCatalog returns w as VersionCatalog, or ErrNoVersionCatalog.
func AsVersionCatalog(w Writer) (VersionCatalog, error) {
	v, ok := capability[VersionCatalog](w)
	if !ok {
		return nil, ErrNoVersionCatalog
	}
	return v, nil
}

// CreatesVersionsByName reports whether w mints a project version from a
// fixVersions add {"name": token}. True for issuetap (builtIn in-process,
// routed serve, paired home). False for Cloud Jira and Linear (GDK-678).
func CreatesVersionsByName(w Writer) bool {
	vc, err := AsVersionCatalog(w)
	if err != nil {
		return false
	}
	return vc.CreatesVersionsByName()
}

// RemoteLinker is Jira's remote issue links (GDK-1032): a pointer at
// something outside this tracker. gadak writes them only on an
// issuetap-backed origin (builtIn / paired) — a Cloud site would show
// them to the whole team, and a cross-workspace pointer is personal.
type RemoteLinker interface {
	RemoteLinks(ctx context.Context, key string) ([]RemoteLink, error)
	SetRemoteLink(ctx context.Context, key string, rl RemoteLink) error
	DeleteRemoteLink(ctx context.Context, key, id string) error
}

// AsRemoteLinker returns w as RemoteLinker when this workspace's origin is
// issuetap-backed, else ErrNoRemoteLinks. The face test alone would not do:
// a connected Cloud site is the same *jira.Client type and would answer the
// route, publishing a personal cross-workspace pointer to the whole team.
func AsRemoteLinker(cfg *config.Config, w Writer) (RemoteLinker, error) {
	v, ok := w.(RemoteLinker)
	if !ok {
		return nil, ErrNoRemoteLinks
	}
	if !hasRemoteLinks(cfg, w) {
		return nil, ErrNoRemoteLinks
	}
	return v, nil
}

// hasRemoteLinks reports an issuetap-backed origin — built-in
// (in-process) or paired (the home serve's passthrough). Single owner of
// the write gate: the CLI verbs ask here.
func hasRemoteLinks(cfg *config.Config, w any) bool {
	rt, ok := clientTransport(w)
	if !ok {
		return false
	}
	return TransportIsEmbedded(rt) || TransportIsServe(rt)
}

// SyncFetchesRemoteLinks is deliberately narrower than hasRemoteLinks: the
// remote-link read is one request per issue, which is free in-process and
// one round trip per issue everywhere else. So:
//
//   - built-in: always.
//   - paired: never. Its rows arrive through the write-through path (`gadak
//     ref` refreshes the issue it touched) and a sync leaves them alone.
//   - a connected Jira site: only when the workspace asked for it with
//     config.RemoteLinks (GDK-2071). Nothing else fills the table there.
func SyncFetchesRemoteLinks(cfg *config.Config, w any) bool {
	rt, ok := clientTransport(w)
	if !ok {
		return false
	}
	if TransportIsEmbedded(rt) {
		return true
	}
	if TransportIsServe(rt) {
		return false
	}
	return cfg != nil && cfg.RemoteLinks
}

// WritesRemoteLinks is the sync pass's view of the write gate: where gadak
// writes remote links itself, a pass that does not read them must leave the
// rows alone; everywhere else the setting alone decides what the table holds.
func WritesRemoteLinks(cfg *config.Config, w any) bool { return hasRemoteLinks(cfg, w) }

// clientTransport reaches the Jira client behind a Writer. jiraWriter
// embeds *jira.Client rather than being one, so a bare type assertion on
// the Writer misses — and a missed test here reads as "this origin cannot
// do that", which is why the interface below exists instead.
func clientTransport(w any) (http.RoundTripper, bool) {
	c, ok := w.(*jira.Client)
	if !ok {
		if h, hok := w.(interface{ jiraClient() *jira.Client }); hok {
			c, ok = h.jiraClient(), true
		}
	}
	if !ok || c == nil || c.HTTP == nil {
		return nil, false
	}
	return c.HTTP.Transport, true
}

// AsIssueLinker returns w as IssueLinker, or ErrNoIssueLinks.
func AsIssueLinker(w Writer) (IssueLinker, error) {
	v, ok := capability[IssueLinker](w)
	if !ok {
		return nil, ErrNoIssueLinks
	}
	return v, nil
}

// AsCommentEditor returns w as CommentEditor, or ErrNoCommentEdit.
func AsCommentEditor(w Writer) (CommentEditor, error) {
	v, ok := w.(CommentEditor)
	if !ok {
		return nil, ErrNoCommentEdit
	}
	return v, nil
}

// AsCreateFieldCatalog returns w as CreateFieldCatalog, or ErrNoCreateFields.
func AsCreateFieldCatalog(w Writer) (CreateFieldCatalog, error) {
	v, ok := capability[CreateFieldCatalog](w)
	if !ok {
		return nil, ErrNoCreateFields
	}
	return v, nil
}

// AsMediaRef returns w as MediaRef, or ErrNoMediaRef.
func AsMediaRef(w Writer) (MediaRef, error) {
	v, ok := capability[MediaRef](w)
	if !ok {
		return nil, ErrNoMediaRef
	}
	return v, nil
}

// *jira.Client still matches Writer's method set (the DTO names alias the
// HTTP payload types) and implements every optional face. WriterFor wraps
// it in jiraWriter so callers cannot punch through to the HTTP client.
var _ Writer = (*jira.Client)(nil)
var _ VersionCatalog = (*jira.Client)(nil)
var _ IssueLinker = (*jira.Client)(nil)
var _ CreateFieldCatalog = (*jira.Client)(nil)
var _ MediaRef = (*jira.Client)(nil)
var _ CommentEditor = (*jira.Client)(nil)

// ResolveCreateSource picks the origin a create files to — the create-side
// sibling of WriterFor's per-key routing. A project the mirror already
// knows as Linear routes there (same idea as store.KeySource; create has
// no issue key yet, so the project key is the only routing fact); a
// Linear-only workspace (no Atlassian credential) always routes to Linear,
// even before the first team is mirrored. CLI withCreateSession and REST
// createWriter both call this — one routing rule, not two copies that can
// drift (GDK-820).
func ResolveCreateSource(ctx context.Context, cfg *config.Config, db *store.DB, project string) (string, error) {
	if proj := strings.TrimSpace(project); proj != "" && db != nil {
		src, err := db.ProjectSource(ctx, proj)
		if err != nil {
			return "", err
		}
		if src == "linear" {
			return "linear", nil
		}
	}
	if cfg.HasLinearCredential() && !cfg.HasAtlassianCredential() {
		return "linear", nil
	}
	return "", nil
}

// WriterFor picks the write path for one issue's source — the caller reads
// it from the mirror (store.KeySource), because a key's shape cannot tell a
// Linear "MID-5" from a Jira "MID-5". Jira and built-in rows share the
// Jira client (wrapped); "linear" routes to the GraphQL adapter (GDK-361).
// An empty source (a key the mirror does not know yet, or a create) routes
// to the default origin.
func WriterFor(cfg *config.Config, source string) (Writer, error) {
	if source == "linear" {
		return newLinearWriter(cfg)
	}
	c, err := Client(cfg)
	if err != nil {
		return nil, err
	}
	return newJiraWriter(c), nil
}

// SprintBoard is the sprint surface of the write path (GDK-1655). A Jira
// origin answers it from Jira Software's boards and sprints; a Linear origin
// from its cycles — one board per team, the cycle ids derived into the
// sprint integer space (GDK-1667). What Linear cannot carry is the state
// verb: a cycle begins and ends by its dates, so UpdateSprint's "state" key
// refuses (ErrLinearCycleByDates) instead of guessing. The built-in tracker
// has no sprints at all; there is no fallback — a workspace on it says so.
type SprintBoard interface {
	MoveToSprint(ctx context.Context, sprintID int64, keys []string) error
	MoveToBacklog(ctx context.Context, keys []string) error
	CreateSprint(ctx context.Context, boardID int64, name, goal string) (Sprint, error)
	UpdateSprint(ctx context.Context, sprintID int64, fields map[string]any) (Sprint, error)
}

// SprintMoveError is a move that stopped after some of its issues had moved.
// NotMoved starts with the one that failed. A move that failed before any
// issue moved returns the origin's own error.
type SprintMoveError struct {
	Moved    []string
	NotMoved []string
	Err      error
}

func (e *SprintMoveError) Error() string {
	return fmt.Sprintf("moving %s failed: %v (moved: %s; not moved: %s)",
		e.NotMoved[0], e.Err, strings.Join(e.Moved, ", "), strings.Join(e.NotMoved, ", "))
}

func (e *SprintMoveError) Unwrap() error { return e.Err }

// Sprint is one sprint as the origin states it back after a write.
type Sprint struct {
	ID    int64
	Name  string
	State string
}

// ErrNoSprints is the refusal for an origin with no sprints.
var ErrNoSprints = unsupported("this origin has no sprints — sprints are Jira Software's and Linear's cycles, and this workspace's origin is neither")

// ErrLinearCycleByDates is the refusal for starting or closing a sprint on a
// Linear origin: a cycle has no state to flip — it begins and ends by its
// dates, so the edit belongs in Linear's cycle settings (or the date fields,
// which UpdateSprint does carry).
var ErrLinearCycleByDates = unsupported("Linear cycles start and end by their dates — edit the cycle's dates in Linear; gadak does not start or close them")

// ErrLinearCycleCadence is what Linear's own refusal of cycleCreate is
// translated into (GDK-1678). Measured on a workspace with cycles switched
// on: the mutation is in the schema and the server answers "Cycle creation
// is not supported." — cycles come from the team's cadence setting, not from
// a call. The origin's sentence is kept in the wrapped error; this one says
// what to do instead.
var ErrLinearCycleCadence = unsupported("Linear generates its cycles from the team's cadence — set the cadence in the team's settings; gadak does not file one")

// AsSprintBoard returns w as SprintBoard, or ErrNoSprints.
func AsSprintBoard(w Writer) (SprintBoard, error) {
	v, ok := capability[SprintBoard](w)
	if !ok {
		return nil, ErrNoSprints
	}
	return v, nil
}

// capability asserts T on w, then on whatever w wraps. Decorators around a
// Writer (the actor trailer) embed the interface, which promotes only the
// methods Writer declares — every optional capability underneath is
// invisible to a plain type assertion (GDK-1655).
func capability[T any](w Writer) (T, bool) {
	for {
		if v, ok := w.(T); ok {
			return v, true
		}
		u, ok := w.(interface{ Unwrap() Writer })
		if !ok {
			var zero T
			return zero, false
		}
		w = u.Unwrap()
	}
}
