// Package fakekdrive is an in-memory kDrive API v2 server for end-to-end tests.
//
// It follows the wire contract of the real API as far as kdrive-fuse uses it:
// the routes, the "data" envelope, the xxh3 upload hashes, the required
// Content-Length, and the data.file shape of the upload session finish reply
// (as read by the official desktop-kDrive client). Routes it doesn't know
// are refused and recorded, see Unhandled. Replies are written with literal
// JSON keys, not with the client's own structs, so a wrong struct tag in the
// client can't be hidden by the same tag here.
package fakekdrive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zeebo/xxh3"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

// RootID is the id of the drive root folder.
const RootID int64 = 1

type node struct {
	info    domain.FileInfo
	content []byte
}

type session struct {
	params map[string]string // start body
	chunks map[int64][]byte  // by chunk number
	hashes map[int64]string  // by chunk number
}

// Server is a running fake kDrive API. Call Close when done.
type Server struct {
	*httptest.Server
	token   string
	driveID string

	mu        sync.Mutex
	nodes     map[int64]*node
	nextID    int64
	clock     int64
	sessions  map[string]*session
	unhandled []string
}

// New starts a fake API that accepts only the given bearer token and drive id.
func New(token, driveID string) *Server {
	s := &Server{
		token:    token,
		driveID:  driveID,
		nodes:    map[int64]*node{},
		nextID:   100,
		clock:    time.Now().Unix(), // the client sends real times too
		sessions: map[string]*session{},
	}
	s.nodes[RootID] = &node{info: domain.FileInfo{ID: RootID, Name: "root", Type: domain.FileTypeDir}}

	mux := http.NewServeMux()
	// Routes are on API v2, except last-modified: the real API only has it
	// in v3.
	routes := map[string]http.HandlerFunc{
		"GET /2/drive/{drive}/files/{id}/files":               s.list,
		"GET /2/drive/{drive}/files/{id}":                     s.stat,
		"GET /2/drive/{drive}/files/{id}/download":            s.download,
		"POST /2/drive/{drive}/files/{id}/directory":          s.mkdir,
		"DELETE /2/drive/{drive}/files/{id}":                  s.remove,
		"POST /2/drive/{drive}/files/{id}/rename":             s.rename,
		"POST /2/drive/{drive}/files/{id}/move/{dest}":        s.move,
		"POST /3/drive/{drive}/files/{id}/last-modified":      s.setMtime,
		"POST /2/drive/{drive}/upload":                        s.upload,
		"POST /2/drive/{drive}/upload/session/start":          s.sessionStart,
		"POST /2/drive/{drive}/upload/session/{token}/chunk":  s.sessionChunk,
		"POST /2/drive/{drive}/upload/session/{token}/finish": s.sessionFinish,
		"DELETE /2/drive/{drive}/upload/session/{token}":      s.sessionCancel,
	}
	for pattern, h := range routes {
		mux.HandleFunc(pattern, s.guard(h))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.unhandled = append(s.unhandled, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		// 400, not 501: the client retries 5xx for ~30 s before giving up.
		writeErr(w, http.StatusBadRequest, "not_implemented_in_fake")
	})
	s.Server = httptest.NewServer(mux)
	return s
}

// BaseURL is the value for KDRIVE_BASE_URL and KDRIVE_UPLOAD_BASE_URL.
func (s *Server) BaseURL() string { return s.URL + "/2/drive" }

// Unhandled lists the requests that hit no known route.
func (s *Server) Unhandled() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.unhandled...)
}

// Seed creates or replaces the file at p (slash-separated, from the root),
// creating missing folders. It returns the file id.
func (s *Server) Seed(p string, content []byte) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, name := path.Split(strings.Trim(p, "/"))
	parent := RootID
	for seg := range strings.SplitSeq(strings.Trim(dir, "/"), "/") {
		if seg == "" {
			continue
		}
		if c := s.child(parent, seg); c != nil {
			parent = c.info.ID
			continue
		}
		parent = s.create(parent, seg, domain.FileTypeDir, nil, s.tick()).ID
	}
	if c := s.child(parent, name); c != nil {
		c.content = append([]byte(nil), content...)
		c.info.Size = int64(len(content))
		c.info.LastModifiedAt = s.tick()
		return c.info.ID
	}
	return s.create(parent, name, domain.FileTypeFile, content, s.tick()).ID
}

// Lookup returns the metadata and content of the node at p.
func (s *Server) Lookup(p string) (domain.FileInfo, []byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.nodes[RootID]
	for seg := range strings.SplitSeq(strings.Trim(p, "/"), "/") {
		if seg == "" {
			continue
		}
		if cur = s.child(cur.info.ID, seg); cur == nil {
			return domain.FileInfo{}, nil, false
		}
	}
	return cur.info, append([]byte(nil), cur.content...), true
}

// guard checks the bearer token and the drive id, like the real API.
func (s *Server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+s.token {
			writeErr(w, http.StatusUnauthorized, "not_authorized")
			return
		}
		if r.PathValue("drive") != s.driveID {
			writeErr(w, http.StatusNotFound, "drive_not_found")
			return
		}
		h(w, r)
	}
}

// Handlers. Each takes the lock for its whole run: the fake favors
// simplicity over throughput.

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, ok := s.dir(w, r.PathValue("id"))
	if !ok {
		return
	}
	var kids []domain.FileInfo
	for _, n := range s.nodes {
		if n.info.ParentID == dir.info.ID && n.info.ID != RootID {
			kids = append(kids, n.info)
		}
	}
	sort.Slice(kids, func(i, j int) bool { return kids[i].Name < kids[j].Name })
	perPage := atoiDefault(r.URL.Query().Get("per_page"), 10) // the real default is 10
	page := atoiDefault(r.URL.Query().Get("page"), 1)
	lo := min((page-1)*perPage, len(kids))
	hi := min(lo+perPage, len(kids))
	out := make([]map[string]any, 0, hi-lo)
	for _, k := range kids[lo:hi] {
		out = append(out, wire(k))
	}
	writeData(w, http.StatusOK, out)
}

func (s *Server) stat(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := s.node(w, r.PathValue("id")); ok {
		writeData(w, http.StatusOK, wire(n.info))
	}
}

func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	n, ok := s.node(w, r.PathValue("id"))
	if ok && n.info.IsDir() {
		writeErr(w, http.StatusBadRequest, "not_a_file")
		ok = false
	}
	var content []byte
	var name string
	var mtime int64
	if ok {
		content, name, mtime = n.content, n.info.Name, n.info.LastModifiedAt
	}
	s.mu.Unlock()
	if ok {
		// ServeContent also answers Range requests.
		http.ServeContent(w, r, name, time.Unix(mtime, 0), bytes.NewReader(content))
	}
}

func (s *Server) mkdir(w http.ResponseWriter, r *http.Request) {
	var body struct{ Name string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		writeErr(w, http.StatusBadRequest, "invalid_name")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, ok := s.dir(w, r.PathValue("id"))
	if !ok {
		return
	}
	if s.child(dir.info.ID, body.Name) != nil {
		writeErr(w, http.StatusConflict, "conflict_error")
		return
	}
	writeData(w, http.StatusOK, wire(s.create(dir.info.ID, body.Name, domain.FileTypeDir, nil, s.tick())))
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.node(w, r.PathValue("id"))
	if !ok {
		return
	}
	if n.info.ID == RootID {
		writeErr(w, http.StatusForbidden, "cannot_delete_root")
		return
	}
	s.drop(n.info.ID)
	writeData(w, http.StatusOK, map[string]any{"cancel_id": fmt.Sprintf("cancel-%d", n.info.ID), "valid_until": s.clock + 86400})
}

func (s *Server) rename(w http.ResponseWriter, r *http.Request) {
	var body struct{ Name string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		writeErr(w, http.StatusBadRequest, "invalid_name")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.node(w, r.PathValue("id"))
	if !ok {
		return
	}
	if c := s.child(n.info.ParentID, body.Name); c != nil && c != n {
		writeErr(w, http.StatusConflict, "conflict_error")
		return
	}
	n.info.Name = body.Name
	writeData(w, http.StatusOK, wire(n.info))
}

func (s *Server) move(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.node(w, r.PathValue("id"))
	if !ok {
		return
	}
	dest, ok := s.dir(w, r.PathValue("dest"))
	if !ok {
		return
	}
	if s.child(dest.info.ID, n.info.Name) != nil {
		writeErr(w, http.StatusConflict, "conflict_error")
		return
	}
	n.info.ParentID = dest.info.ID
	writeData(w, http.StatusOK, true)
}

func (s *Server) setMtime(w http.ResponseWriter, r *http.Request) {
	var body struct {
		LastModifiedAt int64 `json:"last_modified_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.LastModifiedAt <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_last_modified_at")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := s.node(w, r.PathValue("id")); ok {
		n.info.LastModifiedAt = body.LastModifiedAt
		writeData(w, http.StatusOK, wire(n.info))
	}
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	body, ok := readSized(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if q.Get("total_size") != strconv.Itoa(len(body)) {
		writeErr(w, http.StatusBadRequest, "total_size_mismatch")
		return
	}
	if q.Get("total_chunk_hash") != hashOf(body) {
		writeErr(w, http.StatusBadRequest, "hash_mismatch")
		return
	}
	params := map[string]string{}
	for k := range q {
		params[k] = q.Get(k)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if info, status, code := s.store(params, body); status != http.StatusOK {
		writeErr(w, status, code)
	} else {
		writeData(w, http.StatusOK, wire(info))
	}
}

func (s *Server) sessionStart(w http.ResponseWriter, r *http.Request) {
	params, ok := decodeParams(w, r)
	if !ok {
		return
	}
	if atoiDefault(params["total_chunks"], 0) < 1 {
		writeErr(w, http.StatusBadRequest, "invalid_total_chunks")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	token := fmt.Sprintf("session-%d", s.tick())
	s.sessions[token] = &session{params: params, chunks: map[int64][]byte{}, hashes: map[int64]string{}}
	writeData(w, http.StatusOK, map[string]any{"token": token, "result": true})
}

func (s *Server) sessionChunk(w http.ResponseWriter, r *http.Request) {
	body, ok := readSized(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	number := int64(atoiDefault(q.Get("chunk_number"), 0))
	if number < 1 || q.Get("chunk_size") != strconv.Itoa(len(body)) {
		writeErr(w, http.StatusBadRequest, "invalid_chunk")
		return
	}
	if q.Get("chunk_hash") != hashOf(body) {
		writeErr(w, http.StatusBadRequest, "hash_mismatch")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[r.PathValue("token")]
	if sess == nil {
		writeErr(w, http.StatusNotFound, "session_not_found")
		return
	}
	sess.chunks[number] = body
	sess.hashes[number] = q.Get("chunk_hash")
	writeData(w, http.StatusOK, map[string]any{"received_bytes": len(body)})
}

func (s *Server) sessionFinish(w http.ResponseWriter, r *http.Request) {
	params, ok := decodeParams(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	token := r.PathValue("token")
	sess := s.sessions[token]
	if sess == nil {
		writeErr(w, http.StatusNotFound, "session_not_found")
		return
	}
	total := int64(atoiDefault(sess.params["total_chunks"], 0))
	if int64(atoiDefault(params["total_chunks"], 0)) != total || int64(len(sess.chunks)) != total {
		writeErr(w, http.StatusBadRequest, "missing_chunks")
		return
	}
	// total_chunk_hash is xxh3 over the per-chunk hex digests, in chunk order.
	h := xxh3.New()
	var content []byte
	for n := int64(1); n <= total; n++ {
		chunk, ok := sess.chunks[n]
		if !ok {
			writeErr(w, http.StatusBadRequest, "missing_chunks")
			return
		}
		_, _ = h.Write([]byte(strings.TrimPrefix(sess.hashes[n], "xxh3:")))
		content = append(content, chunk...)
	}
	if params["total_chunk_hash"] != fmt.Sprintf("xxh3:%016x", h.Sum64()) {
		writeErr(w, http.StatusBadRequest, "hash_mismatch")
		return
	}
	if sess.params["total_size"] != strconv.Itoa(len(content)) {
		writeErr(w, http.StatusBadRequest, "total_size_mismatch")
		return
	}
	store := maps.Clone(sess.params)
	store["last_modified_at"] = params["last_modified_at"]
	info, status, code := s.store(store, content)
	if status != http.StatusOK {
		writeErr(w, status, code)
		return
	}
	delete(s.sessions, token)
	// The real reply nests the file under data.file.
	writeData(w, http.StatusOK, map[string]any{"token": token, "result": true, "file": wire(info)})
}

func (s *Server) sessionCancel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, r.PathValue("token"))
	writeData(w, http.StatusOK, true)
}

// store creates or edits a file from upload parameters. Caller holds mu.
func (s *Server) store(p map[string]string, content []byte) (domain.FileInfo, int, string) {
	mtime := int64(atoiDefault(p["last_modified_at"], 0))
	if mtime == 0 {
		mtime = s.tick()
	}
	if id := int64(atoiDefault(p["file_id"], 0)); id != 0 {
		n := s.nodes[id]
		if n == nil || n.info.IsDir() {
			return domain.FileInfo{}, http.StatusNotFound, "object_not_found"
		}
		n.content = content
		n.info.Size = int64(len(content))
		n.info.LastModifiedAt = mtime
		return n.info, http.StatusOK, ""
	}
	parent := s.nodes[int64(atoiDefault(p["directory_id"], 0))]
	name := p["file_name"]
	if parent == nil || !parent.info.IsDir() || name == "" {
		return domain.FileInfo{}, http.StatusBadRequest, "invalid_destination"
	}
	if existing := s.child(parent.info.ID, name); existing != nil {
		switch p["conflict"] {
		case "version":
			existing.content = content
			existing.info.Size = int64(len(content))
			existing.info.LastModifiedAt = mtime
			return existing.info, http.StatusOK, ""
		case "rename":
			name = s.freeName(parent.info.ID, name)
		default:
			return domain.FileInfo{}, http.StatusConflict, "conflict_error"
		}
	}
	return s.create(parent.info.ID, name, domain.FileTypeFile, content, mtime), http.StatusOK, ""
}

// Helpers below expect mu to be held.

func (s *Server) tick() int64 {
	s.clock++
	return s.clock
}

func (s *Server) create(parent int64, name string, t domain.FileType, content []byte, mtime int64) domain.FileInfo {
	s.nextID++
	n := &node{
		info: domain.FileInfo{
			ID: s.nextID, Name: name, Type: t, Size: int64(len(content)),
			CreatedAt: mtime, LastModifiedAt: mtime, ParentID: parent,
		},
		content: append([]byte(nil), content...),
	}
	s.nodes[n.info.ID] = n
	return n.info
}

func (s *Server) child(parent int64, name string) *node {
	for _, n := range s.nodes {
		if n.info.ParentID == parent && n.info.Name == name && n.info.ID != RootID {
			return n
		}
	}
	return nil
}

// freeName returns "name (N).ext" with the first free N, like the real API.
func (s *Server) freeName(parent int64, name string) string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		if c := fmt.Sprintf("%s (%d)%s", base, i, ext); s.child(parent, c) == nil {
			return c
		}
	}
}

func (s *Server) drop(id int64) {
	for _, n := range s.nodes {
		if n.info.ParentID == id && n.info.ID != RootID {
			s.drop(n.info.ID)
		}
	}
	delete(s.nodes, id)
}

func (s *Server) node(w http.ResponseWriter, rawID string) (*node, bool) {
	id, err := strconv.ParseInt(rawID, 10, 64)
	if n := s.nodes[id]; err == nil && n != nil {
		return n, true
	}
	writeErr(w, http.StatusNotFound, "object_not_found")
	return nil, false
}

func (s *Server) dir(w http.ResponseWriter, rawID string) (*node, bool) {
	n, ok := s.node(w, rawID)
	if ok && !n.info.IsDir() {
		writeErr(w, http.StatusBadRequest, "not_a_directory")
		return nil, false
	}
	return n, ok
}

// readSized reads a binary body. The real API rejects chunked bodies, so a
// request with no Content-Length is refused.
func readSized(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
		writeErr(w, http.StatusLengthRequired, "content_length_required")
		return nil, false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read_body")
		return nil, false
	}
	return body, true
}

// decodeParams reads a JSON object whose values may be strings or numbers
// (the client sends both) and returns them as strings.
func decodeParams(w http.ResponseWriter, r *http.Request) (map[string]string, bool) {
	var raw map[string]any
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return nil, false
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = fmt.Sprint(v)
	}
	return out, true
}

// wire is the API's JSON form of a file.
func wire(i domain.FileInfo) map[string]any {
	return map[string]any{
		"id": i.ID, "name": i.Name, "type": string(i.Type), "size": i.Size,
		"created_at": i.CreatedAt, "last_modified_at": i.LastModifiedAt,
		"parent_id": i.ParentID, "mime_type": i.MimeType,
	}
}

func hashOf(b []byte) string { return fmt.Sprintf("xxh3:%016x", xxh3.Hash(b)) }

func atoiDefault(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

func writeData(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "data": data})
}

func writeErr(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": "error", "error": map[string]string{"code": code}})
}
