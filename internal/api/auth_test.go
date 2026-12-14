package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/alexedwards/argon2id"
)

func TestAuthFlow(t *testing.T) {
	hash, err := argon2id.CreateHash("correct horse", &argon2id.Params{Memory: 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32})
	if err != nil {
		t.Fatal(err)
	}
	h := New(NewAuth(func() string { return hash }), Deps{Static: fstest.MapFS{"index.html": {Data: []byte("hi")}}})

	do := func(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	jsonHdr := map[string]string{"Content-Type": "application/json"}

	if w := do("GET", "/api/info", "", nil); w.Code != 401 {
		t.Fatalf("info without session: got %d", w.Code)
	}
	if w := do("GET", "/", "", nil); w.Code != 200 {
		t.Fatalf("static: got %d", w.Code)
	}
	if w := do("POST", "/api/login", `{"password":"nope"}`, jsonHdr); w.Code != 401 {
		t.Fatalf("wrong password: got %d", w.Code)
	}
	if w := do("POST", "/api/login", `{"password":"correct horse"}`, nil); w.Code != 400 {
		t.Fatalf("login without json content type: got %d", w.Code)
	}
	w := do("POST", "/api/login", `{"password":"correct horse"}`, jsonHdr)
	if w.Code != 200 {
		t.Fatalf("login: got %d %s", w.Code, w.Body)
	}
	var out struct{ CSRF string }
	json.Unmarshal(w.Body.Bytes(), &out)
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("cookie must be HttpOnly + SameSite=Strict")
	}
	sess := map[string]string{"Cookie": cookie.Name + "=" + cookie.Value}

	if w := do("GET", "/api/info", "", sess); w.Code != 200 {
		t.Fatalf("info with session: got %d", w.Code)
	}
	if w := do("POST", "/api/logout", "", sess); w.Code != 403 {
		t.Fatalf("logout without csrf: got %d", w.Code)
	}
	sess["X-CSRF-Token"] = out.CSRF
	if w := do("POST", "/api/logout", "", sess); w.Code != 200 {
		t.Fatalf("logout with csrf: got %d", w.Code)
	}
	if w := do("GET", "/api/info", "", sess); w.Code != 401 {
		t.Fatalf("info after logout: got %d", w.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	a := NewAuth(func() string { return "" })
	now := time.Now()
	for i := range loginLimit {
		if !a.allow("1.2.3.4", now) {
			t.Fatalf("attempt %d blocked", i)
		}
	}
	if a.allow("1.2.3.4", now) {
		t.Fatal("attempt over limit allowed")
	}
	if !a.allow("5.6.7.8", now) {
		t.Fatal("other IP blocked")
	}
	if !a.allow("1.2.3.4", now.Add(loginWindow)) {
		t.Fatal("not allowed again after window")
	}
}
