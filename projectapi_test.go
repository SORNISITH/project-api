package projectapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	dbconnector "github.com/SORNISITH/db-connector"
	"github.com/gin-gonic/gin"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func eachDatabase(t *testing.T, test func(t *testing.T, db *sql.DB, dialect, prefix string)) {
	for name, dsn := range map[string]string{
		"sqlite":   filepath.Join(t.TempDir(), "test.db"),
		"postgres": env("DB_TEST_POSTGRES_DSN", "postgres://nzshare:nzshare@127.0.0.1:5432/nzshare?sslmode=disable"),
		"mysql":    env("DB_TEST_MYSQL_DSN", "nzshare:nzshare@tcp(127.0.0.1:3306)/nzshare?parseTime=true"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := dbconnector.Open(ctx, dbconnector.Config{Dialect: dbconnector.Dialect(name), DSN: dsn})
			if err != nil {
				if name == "sqlite" {
					t.Fatal(err)
				}
				t.Skip("no server: ", err)
			}
			prefix := fmt.Sprintf("nz_t%d_", time.Now().UnixNano()%1e10)
			t.Cleanup(func() {
				for _, table := range []string{"people", "projects", "members", "tasks", "approvals", "messages"} {
					if _, err := db.DB.Exec("DROP TABLE IF EXISTS " + prefix + table); err != nil {
						t.Error(err)
					}
				}
				db.Close()
			})
			test(t, db.DB, name, prefix)
		})
	}
}

type signedIn struct{}

func (signedIn) CurrentUser(c *gin.Context) (authapi.User, bool) {
	name := c.GetHeader("X-User")
	return authapi.User{ID: name, Username: name, Email: name + "@example.com"}, name != ""
}
func (signedIn) InjectUser() gin.HandlerFunc { return func(*gin.Context) {} }
func (a signedIn) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := a.CurrentUser(c); !ok {
			c.AbortWithStatus(http.StatusUnauthorized)
		}
	}
}

func TestProjectStory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, prefix string) {
		r, told := gin.New(), []string{}
		m := New(Config{Router: r, Auth: signedIn{}, DB: db, Dialect: dialect, TablePrefix: prefix, Limit: func(*gin.Context) {},
			Manager: func(u authapi.User) bool { return u.ID == "boss" }, OnEvent: func(_ context.Context, e Event) { told = append(told, e.Kind+" "+e.For) }})
		if err := m.Init(); err != nil {
			t.Fatal(err)
		}
		call := func(who, method, path, body string, status int, into any) string {
			t.Helper()
			q := httptest.NewRequest(method, "/api/projects"+path, strings.NewReader(body))
			if len(who) == 26 {
				q.Header.Set(CodeHeader, who)
			} else {
				q.Header.Set("X-User", who)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, q)
			if w.Code != status {
				t.Fatalf("%s %s %s: %d, want %d: %s", who, method, path, w.Code, status, w.Body)
			}
			if into != nil {
				if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
					t.Fatal(err, w.Body)
				}
			}
			return w.Body.String()
		}

		// The first project; strangers and new accounts see nothing.
		var p Project
		call("", "GET", "/me", "", 401, nil)
		call("dev", "POST", "", `{"name":"Shop"}`, 403, nil)
		call("boss", "POST", "", `{"name":"Shop","live":"javascript:alert(1)"}`, 400, nil)
		call("boss", "POST", "", `{"name":"Shop","client":"Sok","email":"sok@example.com","summary":"A shop","repo":"https://example.com/repo","ci":"https://example.com/ci","note":"secret note","due":"2026-12-31"}`, 200, &p)
		path := "/" + p.ID
		var home Dashboard
		if call("dev", "GET", "/me", "", 200, &home); home.Me.Role != "" || len(home.Projects)+len(home.Incoming) != 0 {
			t.Error("a new account sees projects", home)
		}
		call("dev", "GET", path, "", 404, nil)
		call("dev", "GET", "/people", "", 403, nil)

		// Apply, get a role, see the incoming project, get a place in it.
		call("dev", "POST", "/apply", `{"name":"Dara","job":"boss","skills":"Go"}`, 400, nil)
		for range 2 {
			call("dev", "POST", "/apply", `{"name":"Dara","job":"developer","skills":"Go"}`, 200, nil)
		}
		if call("boss", "GET", "/me", "", 200, &home); home.Waiting != 1 {
			t.Error("waiting", home.Waiting)
		}
		call("boss", "PUT", path+"/team/dev", `{"job":"developer"}`, 400, nil)
		call("dev", "PUT", "/people/dev", `{"role":"manager"}`, 403, nil)
		call("boss", "PUT", "/people/dev", `{"role":"staff"}`, 204, nil)
		if text := call("dev", "GET", "/me", "", 200, &home); len(home.Incoming) != 1 || strings.Contains(text, "sok") || strings.Contains(text, "Sok") || strings.Contains(text, "secret note") || strings.Contains(text, p.Code) {
			t.Error("incoming", text)
		}
		call("dev", "GET", path, "", 404, nil)
		call("boss", "PUT", path+"/team/dev", `{"job":"client"}`, 400, nil)
		call("boss", "PUT", path+"/team/dev", `{"job":"developer"}`, 204, nil)

		call("boss", "PUT", "/people/boss", `{"role":"guest"}`, 400, nil)
		call("boss", "PUT", path+"/team/boss", `{"job":"lead"}`, 204, nil)
		var people []Person
		if call("boss", "GET", "/people", "", 200, &people); len(people) != 2 || people[0].Role == "" || people[1].Role == "" {
			t.Error("people", people)
		}

		// Tasks: the team works on them, a hidden one stays hidden.
		var task Task
		call("dev", "POST", path+"/tasks", `{"title":"Cart","text":"inner words","user":"nobody"}`, 400, nil)
		call("dev", "POST", path+"/tasks", `{"title":"Cart","text":"inner words","user":"dev"}`, 200, &task)
		call("dev", "POST", path+"/tasks", `{"title":"Rotate keys","hidden":true}`, 200, nil)
		call("dev", "PUT", path+"/tasks/"+task.ID, `{"state":"flying"}`, 400, nil)
		if call("dev", "PUT", path+"/tasks/"+task.ID, `{"state":"testing"}`, 200, &task); task.Title != "Cart" || task.State != Testing || task.User != "dev" {
			t.Error("task", task)
		}
		call("dev", "DELETE", path+"/tasks/"+task.ID, "", 403, nil)
		call("dev", "PUT", path, `{"stage":"build"}`, 403, nil)
		call("dev", "POST", path+"/messages", `{"text":"the client is late","internal":true}`, 204, nil)
		call("dev", "POST", path+"/messages", `{"text":"the cart is ready"}`, 204, nil)
		call("boss", "PUT", path, `{"stage":"flying"}`, 400, nil)
		call("boss", "PUT", path, `{"stage":"build"}`, 200, nil)

		// The client: only the secret link, and nothing internal.
		var ask Approval
		call("dev", "POST", path+"/approvals", `{"title":"Design"}`, 403, nil)
		call("boss", "POST", path+"/approvals", `{"title":"Design","link":"https://example.com/design"}`, 200, &ask)
		call(strings.Repeat("x", 26), "GET", "/client", "", 404, nil)
		var v View
		text := call(p.Code, "GET", "/client", "", 200, &v)
		for _, secret := range []string{"inner words", "Rotate keys", "client is late", "secret note", "example.com/repo", "example.com/ci", p.Code, "sok@example.com", "Dara\",\"job", `"user":"dev"`} {
			if strings.Contains(text, secret) {
				t.Error("the client sees", secret)
			}
		}
		if v.Role != Guest || v.Workers["developer"] != 1 || len(v.Tasks) != 1 || len(v.Approvals) != 1 || len(v.Messages) != 2 || v.Project.Stage != "build" {
			t.Error("client view", text)
		}
		call(p.Code, "POST", "/client/approvals/"+ask.ID, `{}`, 400, nil)
		call(p.Code, "POST", "/client/approvals/"+ask.ID, `{"yes":false}`, 400, nil)
		call("boss", "POST", path+"/approvals/"+ask.ID, `{"yes":true}`, 403, nil)
		call(p.Code, "POST", "/client/approvals/"+ask.ID, `{"yes":false,"text":"too blue"}`, 204, nil)
		call(p.Code, "POST", "/client/approvals/"+ask.ID, `{"yes":true}`, 409, nil)
		call("boss", "DELETE", path+"/approvals/"+ask.ID, "", 409, nil)
		call(p.Code, "POST", "/client/messages", `{"text":"thank you"}`, 204, nil)

		// A client with an account: only their own project, and never internal messages.
		var other Project
		call("boss", "POST", "", `{"name":"Other"}`, 200, &other)
		call("sok", "GET", "/me", "", 200, nil)
		call("boss", "PUT", "/people/sok", `{"role":"guest"}`, 204, nil)
		call("sok", "GET", path, "", 404, nil)
		call("boss", "PUT", path+"/team/sok", `{"job":"developer"}`, 204, nil)
		if text := call("sok", "GET", path, "", 200, &v); v.Role != Guest || v.Workers["developer"] != 1 || strings.Contains(text, "client is late") {
			t.Error("guest view", text)
		}
		call("sok", "GET", "/"+other.ID, "", 404, nil)
		call("sok", "POST", path+"/tasks", `{"title":"x"}`, 403, nil)
		if call("sok", "POST", path+"/messages", `{"text":"hello","internal":true}`, 204, nil); !strings.Contains(call(p.Code, "GET", "/client", "", 200, nil), "hello") {
			t.Error("a guest wrote an internal message")
		}

		// An approval of one project cannot be answered with the link of another one.
		call("boss", "POST", path+"/approvals", `{"title":"Text"}`, 200, &ask)
		call(other.Code, "POST", "/client/approvals/"+ask.ID, `{"yes":true}`, 404, nil)

		// A client who becomes staff loses the places of the client; a new link stops the old one.
		call("boss", "PUT", "/people/sok", `{"role":"staff"}`, 204, nil)
		call("sok", "GET", path, "", 404, nil)
		var fresh struct{ Code string }
		call("boss", "POST", path+"/code", "", 200, &fresh)
		call(p.Code, "GET", "/client", "", 404, nil)
		call(fresh.Code, "GET", "/client", "", 200, nil)

		if err := m.DeleteUser(t.Context(), "dev"); err != nil {
			t.Fatal(err)
		}
		if found, err := m.Task(t.Context(), p.ID, task.ID); err != nil || found.User != "" {
			t.Error("a deleted account keeps a task", found, err)
		}
		if call("dev", "GET", "/me", "", 200, &home); home.Me.Role != "" {
			t.Error("a deleted account keeps its role")
		}
		want := []string{"apply team", "message client", "stage client", "approval client", "answer team", "message team", "message team", "approval client"}
		if !slices.Equal(told, want) {
			t.Error("events", told)
		}
	})
}

func TestSealedLinks(t *testing.T) {
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, prefix string) {
		ctx := t.Context()
		start := func(key string) (*Module, func(code string) int) {
			t.Helper()
			r := gin.New()
			m := New(Config{Router: r, Auth: signedIn{}, DB: db, Dialect: dialect, TablePrefix: prefix, Key: []byte(key)})
			if err := m.Init(); err != nil {
				t.Fatal(err)
			}
			return m, func(code string) int {
				q := httptest.NewRequest("GET", "/api/projects/client", nil)
				q.Header.Set(CodeHeader, code)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, q)
				return w.Code
			}
		}
		plain, _ := start("")
		p, err := plain.Create(ctx, Project{Name: "Shop"})
		if err != nil {
			t.Fatal(err)
		}
		// The first start with a key keeps the old link.
		m, open := start(strings.Repeat("k", 32))
		row, err := one(m.projects.Find(ctx, "WHERE id = ?", p.ID))
		if err != nil || row.Code == p.Code || strings.Contains(row.Sealed, p.Code) || open(p.Code) != 200 || open(row.Code) != 404 {
			t.Fatal(row, open(p.Code), open(row.Code), err)
		}
		if got, err := m.Project(ctx, p.ID); err != nil || got.Code != p.Code || got.Sealed != "" {
			t.Fatal(got, err)
		}
		fresh, err := m.NewCode(ctx, p.ID)
		if got, e := m.Project(ctx, p.ID); err != nil || e != nil || got.Code != fresh || open(fresh) != 200 || open(p.Code) != 404 {
			t.Fatal(got, err, e)
		}
		// Another key: the link still opens, but nobody can read it.
		other, open := start(strings.Repeat("x", 32))
		if got, err := other.Project(ctx, p.ID); err != nil || got.Code != "" || open(fresh) != 200 {
			t.Fatal(got, err)
		}
	})
}
