package confluence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The Confluence Cloud dialect. Cloud removed the v1 content and space routes
// (410 Gone, GDK-2129), so a client from New speaks REST v2 for them. What v2
// does not offer stays on the v1 routes Cloud still documents: CQL search,
// user/bulk, attachment upload and attachment download.
//
// v2 rows differ from the shapes the callers read: accounts are ids without a
// display name, a page names its space by numeric id, and comments are two
// listings. This file translates them into the package's exported types; the
// callers never see which dialect answered.

const (
	v2Path = "/api/v2"
	// v2PageSize is the documented ceiling of every v2 listing used here.
	v2PageSize = 250
	// userBulkSize is the documented ceiling of one user/bulk lookup; ids past
	// it are dropped without an error.
	userBulkSize = 100
)

// v2State is what a Cloud client remembers between calls: the two lookups v1
// used to embed in every row. Fetch-pool workers share it.
type v2State struct {
	mu       sync.Mutex
	spaces   map[string]SpaceRef // space id → key and name
	spaceIDs map[string]string   // space key → id
	users    map[string]string   // account id → display name ("" = the site has none)
}

func newV2State() *v2State {
	return &v2State{
		spaces:   map[string]SpaceRef{},
		spaceIDs: map[string]string{},
		users:    map[string]string{},
	}
}

type v2Version struct {
	Number    int    `json:"number"`
	CreatedAt string `json:"createdAt"`
	Message   string `json:"message"`
	MinorEdit bool   `json:"minorEdit"`
	AuthorID  string `json:"authorId"`
}

func (v v2Version) version() Version {
	return Version{Number: v.Number, When: v.CreatedAt, Message: v.Message,
		MinorEdit: v.MinorEdit, By: User{AccountID: v.AuthorID}}
}

type v2Space struct {
	ID         string `json:"id"`
	Key        string `json:"key"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	HomepageID string `json:"homepageId"`
}

type v2Page struct {
	ID       string      `json:"id"`
	Status   string      `json:"status"`
	Title    string      `json:"title"`
	SpaceID  string      `json:"spaceId"`
	ParentID string      `json:"parentId"`
	Version  v2Version   `json:"version"`
	Body     ContentBody `json:"body"`
	Labels   struct {
		Results []Label `json:"results"`
	} `json:"labels"`
}

type v2Comment struct {
	ID      string      `json:"id"`
	Title   string      `json:"title"`
	PageID  string      `json:"pageId"`
	Version v2Version   `json:"version"`
	Body    ContentBody `json:"body"`
}

func (cm v2Comment) comment(parentID string) Comment {
	return Comment{ID: cm.ID, Title: cm.Title, Body: cm.Body,
		Version: cm.Version.version(), ParentID: parentID}
}

type v2Attachment struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	MediaType string      `json:"mediaType"`
	FileSize  json.Number `json:"fileSize"`
	Version   v2Version   `json:"version"`
}

// listV2 walks one v2 listing to its end along _links.next.
func listV2[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	out := []T{}
	for path != "" {
		var page struct {
			Results []T `json:"results"`
			Links   struct {
				Next string `json:"next"`
			} `json:"_links"`
		}
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Results...)
		path = c.nextPath(page.Links.Next)
	}
	return out, nil
}

// noteSpace remembers a space row and returns it in the exported shape.
func (c *Client) noteSpace(s v2Space) Space {
	c.cloud.mu.Lock()
	c.cloud.spaces[s.ID] = SpaceRef{Key: s.Key, Name: s.Name}
	c.cloud.spaceIDs[s.Key] = s.ID
	c.cloud.mu.Unlock()
	out := Space{Key: s.Key, Name: s.Name, Type: s.Type}
	if s.HomepageID != "" {
		out.Homepage = &SpaceHomepage{ID: s.HomepageID}
	}
	return out
}

func (c *Client) spacesV2(ctx context.Context) ([]Space, error) {
	rows, err := listV2[v2Space](ctx, c, fmt.Sprintf("%s/spaces?limit=%d", v2Path, v2PageSize))
	if err != nil {
		return nil, err
	}
	out := make([]Space, 0, len(rows))
	for _, s := range rows {
		out = append(out, c.noteSpace(s))
	}
	return out, nil
}

// spaceV2 looks a space up by key. v2 answers an unknown key with an empty
// listing rather than a 404, so the absence is named here.
func (c *Client) spaceV2(ctx context.Context, key string) (Space, error) {
	p := fmt.Sprintf("%s/spaces?keys=%s", v2Path, url.QueryEscape(key))
	rows, err := listV2[v2Space](ctx, c, p)
	if err != nil {
		return Space{}, err
	}
	if len(rows) == 0 {
		return Space{}, fmt.Errorf("GET %s: %w: no space with key %q", p, ErrNotFound, key)
	}
	return c.noteSpace(rows[0]), nil
}

func (c *Client) spaceIDOf(ctx context.Context, key string) (string, error) {
	c.cloud.mu.Lock()
	id := c.cloud.spaceIDs[key]
	c.cloud.mu.Unlock()
	if id != "" {
		return id, nil
	}
	sp, err := c.spaceV2(ctx, key)
	if err != nil {
		return "", err
	}
	c.cloud.mu.Lock()
	defer c.cloud.mu.Unlock()
	return c.cloud.spaceIDs[sp.Key], nil
}

func (c *Client) spaceRefOf(ctx context.Context, id string) (SpaceRef, error) {
	if id == "" {
		return SpaceRef{}, nil
	}
	c.cloud.mu.Lock()
	ref, ok := c.cloud.spaces[id]
	c.cloud.mu.Unlock()
	if ok {
		return ref, nil
	}
	var s v2Space
	if err := c.do(ctx, http.MethodGet, v2Path+"/spaces/"+url.PathEscape(id), nil, &s); err != nil {
		return SpaceRef{}, err
	}
	sp := c.noteSpace(s)
	return SpaceRef{Key: sp.Key, Name: sp.Name}, nil
}

// nameUsers fills DisplayName on every account reference, asking the site once
// per account for the life of the client. An account the site does not return
// is remembered as nameless.
func (c *Client) nameUsers(ctx context.Context, users ...*User) error {
	c.cloud.mu.Lock()
	asked := map[string]bool{}
	var missing []string
	for _, u := range users {
		if _, ok := c.cloud.users[u.AccountID]; !ok && u.AccountID != "" && !asked[u.AccountID] {
			asked[u.AccountID] = true
			missing = append(missing, u.AccountID)
		}
	}
	c.cloud.mu.Unlock()
	for len(missing) > 0 {
		batch := missing[:min(len(missing), userBulkSize)]
		missing = missing[len(batch):]
		var page struct {
			Results []User `json:"results"`
		}
		p := apiPath + "/user/bulk?" + url.Values{"accountId": batch}.Encode()
		if err := c.do(ctx, http.MethodGet, p, nil, &page); err != nil {
			return err
		}
		c.cloud.mu.Lock()
		for _, id := range batch {
			c.cloud.users[id] = ""
		}
		for _, u := range page.Results {
			c.cloud.users[u.AccountID] = u.DisplayName
		}
		c.cloud.mu.Unlock()
	}
	c.cloud.mu.Lock()
	defer c.cloud.mu.Unlock()
	for _, u := range users {
		u.DisplayName = c.cloud.users[u.AccountID]
	}
	return nil
}

// pageV2 reads one page. status=current keeps v1's answer for a trashed or
// archived page (404): without it v2 returns the page with that status.
func (c *Client) pageV2(ctx context.Context, id string) (Page, error) {
	var p v2Page
	path := fmt.Sprintf("%s/pages/%s?body-format=atlas_doc_format&include-labels=true&include-version=true&status=current",
		v2Path, url.PathEscape(id))
	if err := c.do(ctx, http.MethodGet, path, nil, &p); err != nil {
		return Page{}, err
	}
	out := Page{ID: p.ID, Type: "page", Status: p.Status, Title: p.Title,
		Version: p.Version.version(), Body: p.Body}
	out.Metadata.Labels.Results = p.Labels.Results
	if p.ParentID != "" {
		// v2 names the direct parent only, which is the one entry callers read.
		out.Ancestors = []Ancestor{{ID: p.ParentID}}
	}
	var err error
	if out.Space, err = c.spaceRefOf(ctx, p.SpaceID); err != nil {
		return Page{}, err
	}
	if err := c.nameUsers(ctx, &out.Version.By); err != nil {
		return Page{}, err
	}
	return out, nil
}

// PageParents asks for the direct parent of many pages at once: a page, or a
// folder, which a search hit's ancestors leave out. "" is a page at the top of
// its space, a page missing from the answer one that this account cannot read.
// A Server has no folders and no such route, and the answer is empty.
func (c *Client) PageParents(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if c.cloud == nil {
		return out, nil
	}
	for chunk := range slices.Chunk(ids, v2PageSize) {
		rows, err := listV2[v2Page](ctx, c, fmt.Sprintf("%s/pages?id=%s&limit=%d",
			v2Path, url.QueryEscape(strings.Join(chunk, ",")), v2PageSize))
		if err != nil {
			return nil, err
		}
		for _, p := range rows {
			out[p.ID] = p.ParentID
		}
	}
	return out, nil
}

func (c *Client) pageVersionsV2(ctx context.Context, id string) ([]Version, error) {
	rows, err := listV2[v2Version](ctx, c, fmt.Sprintf("%s/pages/%s/versions?limit=%d",
		v2Path, url.PathEscape(id), v2PageSize))
	if err != nil {
		return nil, err
	}
	out := make([]Version, len(rows))
	users := make([]*User, len(rows))
	for i, v := range rows {
		out[i] = v.version()
		users[i] = &out[i].By
	}
	if err := c.nameUsers(ctx, users...); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// commentKinds are the two halves v1 returned as one child/comment listing.
var commentKinds = [...]string{"footer-comments", "inline-comments"}

func (c *Client) commentsV2(ctx context.Context, pageID string) ([]Comment, error) {
	const query = "?body-format=atlas_doc_format&limit="
	limit := strconv.Itoa(v2PageSize)
	out := []Comment{}
	for _, kind := range commentKinds {
		top, err := listV2[v2Comment](ctx, c, v2Path+"/pages/"+url.PathEscape(pageID)+"/"+kind+query+limit)
		if err != nil {
			return nil, err
		}
		for _, cm := range top {
			out = append(out, cm.comment(""))
			replies, err := listV2[v2Comment](ctx, c, v2Path+"/"+kind+"/"+url.PathEscape(cm.ID)+"/children"+query+limit)
			if err != nil {
				return nil, err
			}
			for _, r := range replies {
				out = append(out, r.comment(cm.ID))
			}
		}
	}
	users := make([]*User, len(out))
	for i := range out {
		users[i] = &out[i].Version.By
	}
	return out, c.nameUsers(ctx, users...)
}

// commentPageV2 names the page a comment sits on. The id does not say which of
// the two kinds it is, and each route answers 404 for the other's.
func (c *Client) commentPageV2(ctx context.Context, id string) (string, error) {
	var err error
	for _, kind := range commentKinds {
		var cm v2Comment
		err = c.do(ctx, http.MethodGet, v2Path+"/"+kind+"/"+url.PathEscape(id), nil, &cm)
		if err == nil {
			return cm.PageID, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return "", err
		}
	}
	return "", err
}

func (c *Client) attachmentsV2(ctx context.Context, pageID string) ([]Attachment, error) {
	rows, err := listV2[v2Attachment](ctx, c, fmt.Sprintf("%s/pages/%s/attachments?limit=%d",
		v2Path, url.PathEscape(pageID), v2PageSize))
	if err != nil {
		return nil, err
	}
	out := make([]Attachment, len(rows))
	users := make([]*User, len(rows))
	for i, a := range rows {
		out[i] = Attachment{ID: a.ID, Title: a.Title, Version: a.Version.version()}
		out[i].Extensions.MediaType = a.MediaType
		out[i].Extensions.FileSize = a.FileSize
		users[i] = &out[i].Version.By
	}
	return out, c.nameUsers(ctx, users...)
}

func v2Body(adf string) map[string]string {
	return map[string]string{"representation": "atlas_doc_format", "value": adf}
}

// createPageV2 returns the new page's id. Without parentID the page lands
// under the space's home page, as it did on v1.
func (c *Client) createPageV2(ctx context.Context, spaceKey, title, adf, parentID string) (string, error) {
	spaceID, err := c.spaceIDOf(ctx, spaceKey)
	if err != nil {
		return "", err
	}
	body := map[string]any{"spaceId": spaceID, "status": "current", "title": title, "body": v2Body(adf)}
	if parentID != "" {
		body["parentId"] = parentID
	}
	var created struct {
		ID string `json:"id"`
	}
	err = c.write(ctx, http.MethodPost, v2Path+"/pages", body, &created)
	return created.ID, err
}

func (c *Client) updatePageV2(ctx context.Context, id, title, adf string, nextVersion int) error {
	body := map[string]any{"id": id, "status": "current", "title": title,
		"body": v2Body(adf), "version": map[string]int{"number": nextVersion}}
	return c.write(ctx, http.MethodPut, v2Path+"/pages/"+url.PathEscape(id), body, nil)
}

func (c *Client) addPageCommentV2(ctx context.Context, pageID, adf string) (Comment, error) {
	var created v2Comment
	body := map[string]any{"pageId": pageID, "body": v2Body(adf)}
	if err := c.write(ctx, http.MethodPost, v2Path+"/footer-comments", body, &created); err != nil {
		return Comment{}, err
	}
	return created.comment(""), nil
}
