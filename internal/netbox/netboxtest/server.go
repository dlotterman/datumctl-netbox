// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Package netboxtest provides an in-memory NetBox REST API for tests. It
// models only what the plugin relies on: nested reference objects, owner and
// custom-field filters, unique datum_id values, and duplicate addresses in the
// global table. Like NetBox, it ignores query parameters it doesn't know.
package netboxtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Server is a fake NetBox.
type Server struct {
	*httptest.Server
	// Version is reported by /api/status/.
	Version string

	mu     sync.Mutex
	nextID int
	store  map[string]map[int]map[string]any // endpoint -> id -> object
	writes int
}

// New starts a fake NetBox. Close it when done.
func New() *Server {
	s := &Server{Version: "4.7.6", nextID: 1, store: map[string]map[int]map[string]any{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Put stores obj at endpoint (such as "ipam/ip-addresses") as if a person
// had created it, and returns its ID. Reference fields must already be nested.
func (s *Server) Put(endpoint string, obj map[string]any) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.put(endpoint, obj)
}

// Get returns a copy of an object, or nil.
func (s *Server) Get(endpoint string, id int) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj := s.store[endpoint][id]
	if obj == nil {
		return nil
	}
	return clone(obj)
}

// Patch changes fields of an object as if a person had edited it.
func (s *Server) Patch(endpoint string, id int, fields map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range fields {
		s.store[endpoint][id][k] = v
	}
}

// All returns every object at endpoint, ordered by ID.
func (s *Server) All(endpoint string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.list(endpoint)
}

// Writes returns the number of POST, PATCH and DELETE requests served.
func (s *Server) Writes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes
}

func (s *Server) put(endpoint string, obj map[string]any) int {
	if s.store[endpoint] == nil {
		s.store[endpoint] = map[int]map[string]any{}
	}
	id := s.nextID
	s.nextID++
	obj["id"] = float64(id)
	s.store[endpoint][id] = obj
	return id
}

func (s *Server) list(endpoint string) []map[string]any {
	ids := make([]int, 0, len(s.store[endpoint]))
	for id := range s.store[endpoint] {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, clone(s.store[endpoint][id]))
	}
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/"), "/")
	if path == "status" {
		writeJSON(w, 200, map[string]any{"netbox-version": s.Version})
		return
	}
	endpoint, id := path, 0
	if i := strings.LastIndex(path, "/"); i > 0 {
		if n, err := strconv.Atoi(path[i+1:]); err == nil {
			endpoint, id = path[:i], n
		}
	}
	var body map[string]any
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	switch {
	case r.Method == http.MethodGet && id == 0:
		var results []map[string]any
		for _, o := range s.list(endpoint) {
			if matches(o, r.URL.Query()) {
				results = append(results, o)
			}
		}
		writeJSON(w, 200, map[string]any{"count": len(results), "next": nil, "results": results})
	case r.Method == http.MethodGet:
		if o := s.store[endpoint][id]; o != nil {
			writeJSON(w, 200, o)
			return
		}
		writeJSON(w, 404, map[string]any{"detail": "Not found."})
	case r.Method == http.MethodPost:
		s.writes++
		obj := nest(body)
		if msg := s.validate(endpoint, 0, obj); msg != nil {
			writeJSON(w, 400, msg)
			return
		}
		s.put(endpoint, obj)
		writeJSON(w, 201, obj)
	case r.Method == http.MethodPatch:
		s.writes++
		cur := s.store[endpoint][id]
		if cur == nil {
			writeJSON(w, 404, map[string]any{"detail": "Not found."})
			return
		}
		next := clone(cur)
		for k, v := range nest(body) {
			if k == "custom_fields" {
				cf, _ := next["custom_fields"].(map[string]any)
				if cf == nil {
					cf = map[string]any{}
				}
				for ck, cv := range v.(map[string]any) {
					cf[ck] = cv
				}
				next[k] = cf
				continue
			}
			next[k] = v
		}
		if msg := s.validate(endpoint, id, next); msg != nil {
			writeJSON(w, 400, msg)
			return
		}
		s.store[endpoint][id] = next
		writeJSON(w, 200, next)
	case r.Method == http.MethodDelete:
		s.writes++
		delete(s.store[endpoint], id)
		w.WriteHeader(204)
	default:
		writeJSON(w, 405, map[string]any{"detail": "Method not allowed."})
	}
}

// validate enforces the two uniqueness rules the plugin meets in practice.
func (s *Server) validate(endpoint string, id int, obj map[string]any) map[string]any {
	cf, _ := obj["custom_fields"].(map[string]any)
	dID, _ := cf["datum_id"].(string)
	for oid, o := range s.store[endpoint] {
		if oid == id {
			continue
		}
		ocf, _ := o["custom_fields"].(map[string]any)
		if dID != "" && ocf["datum_id"] == dID {
			return map[string]any{"custom_fields": []any{"Datum ID: this value must be unique, and it already exists."}}
		}
		if endpoint == "ipam/ip-addresses" && obj["vrf"] == nil && o["vrf"] == nil && sameHost(obj["address"], o["address"]) {
			return map[string]any{"address": []any{fmt.Sprintf("Duplicate IP address found in global table: %v", o["address"])}}
		}
	}
	return nil
}

// refFields are written as IDs and read back as nested objects, as NetBox does.
var refFields = map[string]bool{
	"owner": true, "tenant": true, "group": true, "type": true, "scope_id": false, "vrf": true,
	"cluster": true, "role": true, "platform": true, "site": true, "device_type": true,
	"manufacturer": true, "virtual_machine": true, "device": true, "primary_ip4": true,
	"primary_ip6": true, "primary_mac_address": true,
}

func nest(body map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		if k == "changelog_message" {
			continue
		}
		if f, ok := v.(float64); ok && refFields[k] {
			v = map[string]any{"id": f}
		}
		if k == "ipaddresses" {
			list, _ := v.([]any)
			nested := make([]any, 0, len(list))
			for _, x := range list {
				nested = append(nested, map[string]any{"id": x})
			}
			v = nested
		}
		if k == "status" || (k == "role" && isString(v)) {
			if str, ok := v.(string); ok {
				v = map[string]any{"value": str, "label": str}
			}
		}
		out[k] = v
	}
	return out
}

// matches applies the filters the plugin sends. Unknown parameters are
// ignored, as NetBox ignores them.
func matches(o map[string]any, q map[string][]string) bool {
	for key, vals := range q {
		v := vals[0]
		switch key {
		case "owner_id":
			if fmt.Sprint(refID(o["owner"])) != v {
				return false
			}
		case "id":
			if fmt.Sprint(o["id"]) != v {
				return false
			}
		case "id__gt":
			after, _ := strconv.ParseFloat(v, 64)
			if id, _ := o["id"].(float64); id <= after {
				return false
			}
		case "name", "slug":
			if o[key] != v {
				return false
			}
		case "address":
			if !sameHost(o["address"], v) {
				return false
			}
		case "vrf_id":
			if v == "null" && o["vrf"] != nil {
				return false
			}
		}
	}
	return true
}

func sameHost(a, b any) bool {
	as, _ := a.(string)
	bs, _ := b.(string)
	ha, _, _ := strings.Cut(as, "/")
	hb, _, _ := strings.Cut(bs, "/")
	pa, errA := netip.ParseAddr(ha)
	pb, errB := netip.ParseAddr(hb)
	return errA == nil && errB == nil && pa == pb
}

func refID(v any) any {
	if m, ok := v.(map[string]any); ok {
		return m["id"]
	}
	return nil
}

func isString(v any) bool { _, ok := v.(string); return ok }

func clone(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
