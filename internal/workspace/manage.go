package workspace

// POST /api/v1/workspaces and DELETE /api/v1/workspaces/{name} — the serve
// side of workspace management (GDK-1096). The removal contract is
// remove.go's Remove (shared with the CLI verb); creation reuses
// originbind.SeedBuiltIn, the same core `gadak init --standalone` and
// POST onboarding/standalone seed through, so the web cannot mint a
// workspace shape the CLI paths would treat differently. The paired branch
// (GDK-1099) reuses initPaired's core instead (cmd/gadak/pairing.go):
// decode the offer, prove it against the remote serve, only then write —
// the same verify-before-save the CLI verb enforces.
//
// No Host/Origin/token checks live here: these handlers sit on the outer
// serve mux, where server.GuardBrowser wraps the whole tree, and neither
// Host exemption (PairedOriginHostExempt, PairedMirrorHostExempt) admits
// these paths — a DNS-named Host answers 403 before the handler runs
// (proven by the boundary tests next to buildServeMux).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/originbind"
	"github.com/midagedev/gadak/internal/pairing"
	"github.com/midagedev/gadak/internal/store"
)

// createWorkspaceDoc is the POST /api/v1/workspaces body. kind must be
// spelled by the caller, not defaulted: built-in seeds a local issuetap
// profile, paired registers a remote gadak serve from its one-line offer
// (GDK-1099), and connected stays off this API — it needs a credential
// flow this surface does not own.
type createWorkspaceDoc struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Projects string `json:"projects"`
	Offer    string `json:"offer"`
}

// CreateHandler answers POST /api/v1/workspaces by seeding a built-in
// workspace profile or registering a paired one (kind "paired" + offer).
// The built-in seed is the shared one: config write, default issue
// type, mirror fill. A fill that fails is logged, not failed
// (SeedBuiltIn contract — the workspace exists and writes work; the
// next sync fills). The paired path is createPaired's.
func CreateHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in createWorkspaceDoc
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			manageFail(w, http.StatusBadRequest, "invalid_body")
			return
		}
		// "paired" is this API's request spelling; the workspace it creates
		// reports kind connected (WorkspaceKind — only built-in is its
		// own kind), the same listing semantics the CLI pair produces.
		switch in.Kind {
		case config.KindStandalone, "paired":
		default:
			manageFail(w, http.StatusBadRequest, "unsupported_kind")
			return
		}
		in.Name = strings.TrimSpace(in.Name)
		// "" and "default" name the root workspace, and the root is the
		// onboarding flow's to fill — not this API's to reseed.
		if in.Name == "" || in.Name == "default" {
			manageFail(w, http.StatusBadRequest, "invalid_name")
			return
		}
		// DirFor is the single owner of name validation (same owner Remove
		// uses): separators, "..", and other escapes die here.
		dir, err := config.DirFor(in.Name)
		if err != nil {
			manageFail(w, http.StatusBadRequest, "invalid_name")
			return
		}
		if _, err := os.Stat(dir); err == nil {
			manageFail(w, http.StatusConflict, "exists")
			return
		} else if !os.IsNotExist(err) {
			log.Printf("workspaces: create %s: stat: %v", in.Name, err)
			manageFail(w, http.StatusInternalServerError, "create_failed")
			return
		}
		if in.Kind == "paired" {
			createPaired(w, in, dir)
			return
		}

		// LoadFor on a missing profile returns a dir-bound empty Config
		// (not an error); Save inside the seed writes it into the new
		// profile directory.
		cfg, err := config.LoadFor(in.Name)
		if err != nil {
			log.Printf("workspaces: create %s: load: %v", in.Name, err)
			manageFail(w, http.StatusInternalServerError, "create_failed")
			return
		}
		// The opener holds this new profile's mirror for the fill only —
		// the registry's entries (the serving workspaces) are not touched,
		// and the handle is released as soon as the fill finishes (same
		// coordinates Registry.construct opens with; the CLI's
		// initBuiltIn does the same open/close).
		openMirror := func() (*store.DB, func() error, error) {
			dbPath, err := config.DBPathFor(in.Name)
			if err != nil {
				return nil, nil, err
			}
			db, err := store.Open(dbPath)
			if err != nil {
				return nil, nil, err
			}
			return db, db.Close, nil
		}
		fillErr, err := originbind.SeedBuiltIn(cfg, in.Projects, nil, openMirror)
		if err != nil {
			log.Printf("workspaces: create %s: seed: %v", in.Name, err)
			manageFail(w, http.StatusInternalServerError, "create_failed")
			return
		}
		if fillErr != nil {
			log.Printf("workspaces: create %s: could not fill the mirror yet: %v", in.Name, fillErr)
		}
		// Flush only this profile's origin session. origin.Close() is the
		// process-exit verb: it would checkpoint every live session,
		// including the ones the running serve is writing through.
		if err := origin.CloseBuiltIn(cfg); err != nil {
			log.Printf("workspaces: create %s: flush origin persist: %v", in.Name, err)
			manageFail(w, http.StatusInternalServerError, "origin_flush_failed")
			return
		}

		_, persist := origin.Describe(cfg) // same owner the rm success line uses
		writeManageJSON(w, http.StatusCreated, map[string]string{
			"name":    in.Name,
			"kind":    config.KindStandalone,
			"persist": persist,
		})
	}
}

// createPaired is the kind "paired" branch of POST /api/v1/workspaces:
// register a remote gadak serve as a fresh workspace from its one-line
// pairing offer. The core is initPaired's (cmd/gadak/pairing.go): decode
// the offer, prove it against the serve with one /myself round trip over
// the exact transport the workspace would use, and only then write
// anything (verify-before-save, GDK-433). On failure nothing is written.
// The offer string and token never reach a log line or a response body —
// initPaired's no-echo contract, inherited verbatim. The fresh-directory
// precondition (CreateHandler's exists check) stands in for initPaired's
// "already owns an origin" refusal: a LoadFor on a new directory cannot
// hold an origin, so the duplicate check is not repeated here.
func createPaired(w http.ResponseWriter, in createWorkspaceDoc, dir string) {
	offer, err := pairing.DecodeOffer(in.Offer)
	if err != nil {
		// DecodeOffer's errors name the defect without quoting the payload
		// (offer.go), so the detail can carry them to the web as-is.
		manageFailDetail(w, http.StatusBadRequest, "invalid_offer", err.Error())
		return
	}
	// A v2 offer carries one token per scope (GDK-1498); a workspace binds
	// with the serve token (or origin, pre-v2), never the terminal one —
	// same rule as initPaired in cmd/gadak. The refusal names the scope
	// without quoting the payload, so it can travel to the web as-is.
	token, err := offer.ConsumerToken()
	if err != nil {
		manageFailDetail(w, http.StatusBadRequest, "invalid_offer", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	me, err := origin.VerifyPaired(ctx, offer.Endpoint, token)
	if err != nil {
		if errors.Is(err, jira.ErrAuth) {
			log.Printf("workspaces: pair %s: the serve refused this token", in.Name)
			manageFailDetail(w, http.StatusBadRequest, "pairing_refused",
				"the serve answered but refused this pairing token (401) — ask the home machine to mint a fresh offer")
			return
		}
		// Endpoint only: the user supplied it inside the offer. The
		// underlying transport error is dropped, not forwarded — error
		// text is not a channel this response should have to audit.
		log.Printf("workspaces: pair %s: could not verify the pairing against %s", in.Name, offer.Endpoint)
		manageFailDetail(w, http.StatusBadGateway, "serve_unreachable",
			fmt.Sprintf("could not verify the pairing against %s", offer.Endpoint))
		return
	}
	// Verified. Same write order as initPaired: credential file, identity
	// stamp, config save. SaveRemote creates the profile directory; the
	// LoadFor contract is the built-in branch's (dir-bound empty Config).
	// The verify round trip saw the serve's X-Gadak-Version — record it
	// (GDK-1273), the same fact the CLI door stores.
	if err := pairing.SaveRemote(dir, pairing.Remote{
		Endpoint:      offer.Endpoint,
		Token:         token,
		Label:         offer.Label,
		ServerVersion: origin.PairedServerVersion(offer.Endpoint),
	}); err != nil {
		log.Printf("workspaces: pair %s: save pairing: %v", in.Name, err)
		manageFail(w, http.StatusInternalServerError, "create_failed")
		return
	}
	cfg, err := config.LoadFor(in.Name)
	if err != nil {
		log.Printf("workspaces: pair %s: load: %v", in.Name, err)
		manageFail(w, http.StatusInternalServerError, "create_failed")
		return
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.ApplyVerifiedIdentity(me.ID(), me.DisplayName, store.Now())
		c.Confluence = origin.PairedConfluenceConfig()
		return nil
	}); err != nil {
		log.Printf("workspaces: pair %s: save: %v", in.Name, err)
		manageFail(w, http.StatusInternalServerError, "create_failed")
		return
	}
	writeManageJSON(w, http.StatusCreated, map[string]string{
		"name":     in.Name,
		"kind":     config.KindConnected,
		"endpoint": offer.Endpoint,
		"label":    offer.Label,
		"account":  me.DisplayName,
	})
}

// RemoveHandler answers DELETE /api/v1/workspaces/{name}?yes=1&destroy_origin=1.
// Refusals map from Remove's typed errors; detail reuses the CLI refusal
// wording so both surfaces teach the same next move.
func RemoveHandler(reg *Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.PathValue("name"))
		yes := manageQueryBool(r, "yes")
		destroyOrigin := manageQueryBool(r, "destroy_origin")

		// HTTP-only refusal, deliberately asymmetric with the CLI: the CLI
		// lets you remove the workspace you are in (advisories explain the
		// retarget), but a serve deleting the profile it is serving would
		// pull its own mirror and origin session out from under the
		// running mounts. That removal belongs to a terminal.
		if sameProfile(config.Profile(), name) {
			manageFailDetail(w, http.StatusBadRequest, "self_delete",
				fmt.Sprintf("%q is the workspace this serve is running on — stop serve first, then remove it from a terminal: gadak workspaces rm %s", name, name))
			return
		}

		// The registry's handle (when the mount was ever opened) closes
		// before the directory goes: an open SQLite handle over a deleted
		// directory leaves /w/<name>/ serving a zombie. Only once the removal
		// is certain, though — a refusal must cost the workspace nothing.
		res, err := remove(name, yes, destroyOrigin, "workspaces",
			func() func() { return reg.holdForRemoval(name) })
		if err != nil {
			manageRemoveError(w, name, err)
			return
		}
		writeManageJSON(w, http.StatusOK, map[string]any{
			"removed":          res.Removed,
			"kind":             res.Kind,
			"origin_destroyed": res.OriginDestroyed,
			"advisories":       res.Advisories(),
		})
	}
}

// manageRemoveError maps Remove's typed refusals to the HTTP contract:
// root → root_workspace, missing → not_found (404), unreadable kind →
// kind_unreadable, persist protection → needs_destroy_origin (detail
// carries the persist path, which the CLI line already embeds), missing
// confirmation → needs_yes. Unknown failures are 500s, except name
// validation which is the caller's 400.
func manageRemoveError(w http.ResponseWriter, name string, err error) {
	var root *RootRefusalError
	if errors.As(err, &root) {
		manageFailDetail(w, http.StatusBadRequest, "root_workspace", root.Error())
		return
	}
	var missing *NotFoundError
	if errors.As(err, &missing) {
		manageFail(w, http.StatusNotFound, "not_found")
		return
	}
	var unreadable *KindUnreadableError
	if errors.As(err, &unreadable) {
		manageFailDetail(w, http.StatusBadRequest, "kind_unreadable", unreadable.Error())
		return
	}
	var protect *NeedsDestroyOriginError
	if errors.As(err, &protect) {
		manageFailDetail(w, http.StatusBadRequest, "needs_destroy_origin", protect.Error())
		return
	}
	var confirm *NeedsYesError
	if errors.As(err, &confirm) {
		manageFailDetail(w, http.StatusBadRequest, "needs_yes", confirm.Error())
		return
	}
	var invalid *InvalidNameError
	if errors.As(err, &invalid) {
		manageFail(w, http.StatusBadRequest, "invalid_name")
		return
	}
	log.Printf("workspaces: remove %s: %v", name, err)
	manageFail(w, http.StatusInternalServerError, "remove_failed")
}

// manageQueryBool reads a DELETE query flag: absent or unrecognized is
// false; "1" and "true" (case-insensitive) commit.
func manageQueryBool(r *http.Request, key string) bool {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key))) {
	case "1", "true":
		return true
	}
	return false
}

// writeManageJSON / manageFail mirror the server package's writeJSON/fail
// shape (those are unexported there; ListHandler already carries this
// package's own copy of the same three header lines).
func writeManageJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("workspaces: write response: %v", err)
	}
}

func manageFail(w http.ResponseWriter, status int, code string) {
	writeManageJSON(w, status, map[string]string{"error": code})
}

func manageFailDetail(w http.ResponseWriter, status int, code, detail string) {
	writeManageJSON(w, status, map[string]string{"error": code, "detail": detail})
}
