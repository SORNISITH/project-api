package projectapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
				for _, table := range []string{"people", "projects", "members", "tasks", "approvals", "messages", "customers", "roles", "log"} {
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

		// The time when a task is done: set once, kept by other changes, gone when it is opened again.
		call("dev", "PUT", path+"/tasks/"+task.ID, `{"state":"done"}`, 200, &task)
		at := task.DoneAt
		if call("dev", "PUT", path+"/tasks/"+task.ID, `{"text":"inner words, done"}`, 200, &task); at == 0 || task.DoneAt != at {
			t.Error("time of a finished task", at, task.DoneAt)
		}
		call("dev", "PUT", path+"/tasks/"+task.ID, `{"text":"inner words, done"}`, 200, nil) // nothing new, not in the log
		if call("dev", "PUT", path+"/tasks/"+task.ID, `{"state":"testing"}`, 200, &task); task.DoneAt != 0 {
			t.Error("an open task has an end", task)
		}
		call("dev", "PUT", path, `{"stage":"build"}`, 403, nil)
		call("dev", "POST", path+"/messages", `{"text":"the client is late","internal":true}`, 204, nil)
		call("dev", "POST", path+"/messages", `{"text":"the cart is ready"}`, 204, nil)
		call("boss", "PUT", path, `{"stage":"flying"}`, 400, nil)
		call("boss", "PUT", path, `{"stage":"build"}`, 200, nil)

		// The log: newest first, who did what.
		var seen View
		call("dev", "GET", path, "", 200, &seen)
		did := []string{}
		for _, l := range seen.Log {
			did = append(did, l.Kind+" "+l.Value)
			if l.Name == "" || l.Kind == "task_state" && l.Text != "Cart" {
				t.Error("log", l)
			}
		}
		slices.Sort(did)
		for _, want := range []string{"stage build", "task_state done", "person_in developer", "task_added "} {
			if !slices.Contains(did, want) {
				t.Error("not in the log:", want, did)
			}
		}
		if n := len(slices.DeleteFunc(did, func(s string) bool { return s != "task_changed " })); n != 1 {
			t.Error("changed tasks in the log", n)
		}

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
		if v.Role != Guest || v.Log != nil || v.Workers["developer"] != 1 || len(v.Tasks) != 1 || len(v.Approvals) != 1 || len(v.Messages) != 2 || v.Project.Stage != "build" {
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

func TestRolesCustomersAndLinks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, prefix string) {
		r, ctx := gin.New(), t.Context()
		config := Config{Router: r, Auth: signedIn{}, DB: db, Dialect: dialect, TablePrefix: prefix, Limit: func(*gin.Context) {}, NoClientLogin: true, Key: []byte(strings.Repeat("k", 32)),
			Manager: func(u authapi.User) bool { return u.ID == "boss" }}
		m := New(config)
		if err := m.Init(); err != nil {
			t.Fatal(err)
		}
		call := func(who, method, path, body string, status int, into any) string {
			t.Helper()
			q := httptest.NewRequest(method, "/api/projects"+path, strings.NewReader(body))
			q.Header.Set("X-User", who)
			q.Header.Set(CodeHeader, who)
			w := httptest.NewRecorder()
			if r.ServeHTTP(w, q); w.Code != status {
				t.Fatalf("%s %s %s: %d, want %d: %s", who, method, path, w.Code, status, w.Body)
			}
			if into != nil {
				if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
					t.Fatal(err, w.Body)
				}
			}
			return w.Body.String()
		}

		// A manager looks as another role: fewer rights, nothing is saved. For others the header does nothing.
		look := func(who, role, method, path string, status int) string {
			t.Helper()
			q := httptest.NewRequest(method, "/api/projects"+path, strings.NewReader(`{"name":"X"}`))
			q.Header.Set("X-User", who)
			q.Header.Set(ViewHeader, role)
			w := httptest.NewRecorder()
			if r.ServeHTTP(w, q); w.Code != status {
				t.Fatalf("%s as %s %s %s: %d, want %d: %s", who, role, method, path, w.Code, status, w.Body)
			}
			return w.Body.String()
		}
		if me := look("boss", "tester", "GET", "/me", 200); !strings.Contains(me, `"role":"tester","rights":[]`) && !strings.Contains(me, `"role":"tester"`) {
			t.Error(me)
		}
		look("boss", "tester", "GET", "/people", 403)
		look("boss", "tester", "GET", "/customers", 403)
		look("boss", "developer", "GET", "/customers", 200)
		look("boss", "project_manager", "POST", "", 403)
		look("boss", "project_manager", "POST", "/roles", 403)
		look("boss", "manager", "GET", "/me", 400)
		look("boss", "nothing", "GET", "/people", 403)
		look("viewer", "project_manager", "GET", "/people", 403)
		if me := look("viewer", "project_manager", "GET", "/me", 200); strings.Contains(me, `"role":"project_manager"`) {
			t.Error(me)
		}

		// The first start has the standard roles, a second one adds nothing.
		again := config
		again.Router = nil
		if err := New(again).Init(); err != nil {
			t.Fatal(err)
		}
		roles, err := m.Roles(ctx)
		if err != nil || len(roles) != len(StandardRoles()) || roles[0].ID != "project_manager" || len(roles[0].Rights) != len(Rights()) || len(roles[4].Rights) != 0 {
			t.Fatal(roles, err)
		}
		for _, name := range []string{"dev", "lead", "pm", "tester", "new"} {
			call(name, "GET", "/me", "", 200, nil)
		}
		for name, role := range map[string]string{"dev": "developer", "lead": "lead_developer", "pm": "project_manager", "tester": "tester"} {
			call("boss", "PUT", "/people/"+name, `{"role":"`+role+`"}`, 204, nil)
		}
		call("boss", "PUT", "/people/new", `{"role":"guest"}`, 400, nil)
		call("boss", "PUT", "/people/new", `{"role":"king"}`, 400, nil)
		for _, name := range []string{"dev", "lead", "pm"} {
			call(name, "PUT", "/people/"+name, `{"role":"manager"}`, 403, nil)
			call(name, "POST", "/roles", `{"name":"Mine","rights":["all"]}`, 403, nil)
			call(name, "PUT", "/roles/developer", `{"name":"Developer","rights":["all"]}`, 403, nil)
		}

		// Customers: developers add and remove them, a tester does not see them.
		var sok, eve Customer
		call("tester", "GET", "/customers", "", 403, nil)
		call("new", "GET", "/customers", "", 403, nil)
		call("dev", "POST", "/customers", `{"email":"x@example.com"}`, 400, nil)
		call("dev", "POST", "/customers", `{"name":"Sok","email":"sok@example.com","phone":"012"}`, 200, &sok)
		call("pm", "POST", "/customers", `{"name":"Eve","email":"eve@example.com"}`, 200, &eve)

		var p, own Project
		call("lead", "POST", "", `{"name":"Shop"}`, 403, nil)
		call("pm", "POST", "", `{"name":"Shop","customer":"nobody"}`, 400, nil)
		call("pm", "POST", "", `{"name":"Shop","customer":"`+sok.ID+`"}`, 200, &p)
		if p.Client != "Sok" || p.Email != "sok@example.com" || len(p.Code) != 26 {
			t.Fatal("project", p)
		}
		// A project with only a name and an email finds the same customer.
		if made, err := m.Create(ctx, Project{Name: "Second", Client: "Sok S.", Email: "sok@example.com"}); err != nil || made.Customer != sok.ID {
			t.Error("customer of a new project", made, err)
		} else if _, err := m.Change(ctx, made.ID, func(p *Project) error { p.Closed = true; return nil }); err != nil {
			t.Fatal(err)
		}
		path := "/" + p.ID

		// Everybody sees only their own projects, "all" sees every one.
		call("dev", "GET", path, "", 404, nil)
		call("pm", "GET", path, "", 200, nil)
		call("tester", "GET", "/people", "", 403, nil)
		if text := call("pm", "GET", "/people", "", 200, nil); strings.Contains(text, "@example.com") || strings.Contains(text, `"new"`) {
			t.Error("a project manager sees too much of the people", text)
		}
		call("pm", "PUT", path+"/team/dev", `{"job":"developer"}`, 204, nil)
		call("pm", "PUT", path+"/team/tester", `{"job":"tester"}`, 204, nil)
		call("dev", "PUT", path+"/team/lead", `{"job":"lead"}`, 403, nil)
		call("dev", "PUT", path, `{"stage":"build"}`, 403, nil)
		call("tester", "POST", path+"/tasks", `{"title":"Test it"}`, 200, nil)
		if text := call("tester", "GET", path, "", 200, nil); strings.Contains(text, p.Code) || strings.Contains(text, "sok@") || strings.Contains(text, sok.ID) {
			t.Error("a tester sees the link or the email", text)
		}
		if text := call("dev", "GET", path, "", 200, nil); !strings.Contains(text, p.Code) || !strings.Contains(text, `"role":"staff"`) {
			t.Error("a developer needs the link", text)
		}

		// The link: with an end, removed, new.
		var fresh struct{ Code string }
		call("tester", "POST", path+"/code", `{"days":7}`, 403, nil)
		call("tester", "DELETE", path+"/code", "", 403, nil)
		call("dev", "POST", path+"/code", `{"days":-1}`, 400, nil)
		call("dev", "POST", path+"/code", `{"days":7}`, 200, &fresh)
		call(p.Code, "GET", "/client", "", 404, nil)
		call(fresh.Code, "GET", "/client", "", 200, nil)
		if got, err := m.Project(ctx, p.ID); err != nil || time.Until(time.UnixMilli(got.LinkUntil)).Round(24*time.Hour) != 7*24*time.Hour {
			t.Error("end of the link", got, err)
		}
		if _, err := m.projects.Exec(ctx, "UPDATE {t} SET link_until = ? WHERE id = ?", time.Now().UnixMilli()-1, p.ID); err != nil {
			t.Fatal(err)
		}
		call(fresh.Code, "GET", "/client", "", 410, nil)
		call(fresh.Code, "POST", "/client/messages", `{"text":"late"}`, 410, nil)
		if got, err := m.Project(ctx, p.ID); err != nil || got.Code != "" {
			t.Error("an ended link is still shown", got, err)
		}
		call("dev", "POST", path+"/code", "", 200, &fresh)
		call(fresh.Code, "GET", "/client", "", 200, nil)
		call("dev", "DELETE", path+"/code", "", 204, nil)
		call(fresh.Code, "GET", "/client", "", 410, nil)
		call("dev", "POST", path+"/code", "", 200, &fresh)

		// A change of the customer goes to the project; another customer stops the old link.
		call("dev", "PUT", "/customers/"+sok.ID, `{"name":"Sok Dara","email":"dara@example.com"}`, 200, nil)
		if got, err := m.Project(ctx, p.ID); err != nil || got.Client != "Sok Dara" || got.Email != "dara@example.com" || got.Code != fresh.Code {
			t.Error("changed customer", got, err)
		}
		call("dev", "DELETE", "/customers/"+sok.ID, "", 409, nil)
		call("pm", "PUT", path, `{"customer":"`+eve.ID+`"}`, 200, &own)
		if own.Client != "Eve" || own.Code != "" || !own.LinkOff {
			t.Error("other customer", own)
		}
		call(fresh.Code, "GET", "/client", "", 410, nil)
		own = Project{}
		call("pm", "PUT", path, `{"customer":""}`, 200, &own)
		if own.Customer != "" || own.Client != "" || own.Email != "" {
			t.Error("a project without customer keeps the email", own)
		}
		call("pm", "PUT", path, `{"customer":"`+eve.ID+`"}`, 200, nil)
		var list []Customer
		if call("dev", "GET", "/customers", "", 200, &list); len(list) != 2 || list[0].Name != "Eve" || list[0].Open != 1 || list[1].Projects != 1 || list[1].Open != 0 {
			t.Error("customers", list)
		}
		call("dev", "DELETE", "/customers/"+sok.ID, "", 204, nil)
		call("dev", "DELETE", "/customers/"+sok.ID, "", 404, nil)

		// Roles: a new one, its rights count at once, one in use stays.
		var role Role
		call("boss", "POST", "/roles", `{"name":"Boss of all","rights":["people"]}`, 400, nil)
		call("boss", "POST", "/roles", `{"name":"Seller","rights":["projects"]}`, 200, &role)
		call("boss", "PUT", "/people/new", `{"role":"`+role.ID+`"}`, 204, nil)
		call("boss", "DELETE", "/roles/"+role.ID, "", 409, nil)
		call("new", "POST", "", `{"name":"Mine"}`, 200, &own)
		call("new", "GET", "/"+own.ID, "", 200, nil)
		if text := call("new", "GET", "/customers", "", 200, nil); strings.Contains(text, "@") || !strings.Contains(text, "Eve") {
			t.Error("a seller chooses a customer by name", text)
		}
		call("boss", "PUT", "/roles/"+role.ID, `{"name":"Seller","rights":[]}`, 200, nil)
		call("new", "POST", "", `{"name":"No"}`, 403, nil)
		call("boss", "PUT", "/people/new", `{"role":""}`, 204, nil)
		call("boss", "DELETE", "/roles/"+role.ID, "", 204, nil)

		// Many roles: the rights of all count, a client has only one, nobody loses the own admin role.
		for _, r := range StandardRoles() {
			if r.Duty == "" {
				t.Error("no duty", r.ID)
			}
		}
		call("boss", "PUT", "/people/new", `{"roles":["tester","sales","staff","designer","sales"]}`, 204, nil)
		var many Dashboard
		if call("new", "GET", "/me", "", 200, &many); strings.Join(many.Me.Roles, ",") != "tester,sales,designer" || strings.Join(many.Me.Rights, ",") != "projects,customers,approvals" {
			t.Error("many roles", many.Me)
		}
		call("boss", "DELETE", "/roles/designer", "", 409, nil)
		call("boss", "PUT", "/people/new", `{"roles":["tester","king"]}`, 400, nil)
		call("boss", "PUT", "/people/new", `{"roles":["tester","manager"]}`, 204, nil)
		if call("new", "GET", "/me", "", 200, &many); many.Me.Role != Manager || len(many.Me.Roles) != 2 || len(many.Me.Rights) != len(Rights()) {
			t.Error("admin and tester", many.Me)
		}
		call("new", "PUT", "/people/new", `{"roles":["tester"]}`, 400, nil)
		call("boss", "PUT", "/people/boss", `{"roles":["developer"]}`, 400, nil)
		call("boss", "PUT", "/people/boss", `{"roles":["developer","manager"]}`, 204, nil)
		if call("boss", "GET", "/me", "", 200, &many); strings.Join(many.Me.Roles, ",") != "manager,developer" {
			t.Error("roles of the first admin", many.Me)
		}
		call("boss", "PUT", "/people/new", `{"roles":[]}`, 204, nil)
		call("new", "GET", "/customers", "", 403, nil)

		// Roles from before the duties: they get them once, changed rights stay.
		_, a := m.roles.Exec(ctx, "DELETE FROM {t} WHERE id = 'devops'")
		_, b := m.roles.Exec(ctx, "UPDATE {t} SET duty = '', rights = 'team,customers,approvals,tasks' WHERE id = 'lead_developer'")
		_, c := m.roles.Exec(ctx, "UPDATE {t} SET duty = '', rights = 'tasks' WHERE id = 'support'")
		_, d := m.roles.Exec(ctx, "UPDATE {t} SET duty = ''")
		if err := errors.Join(a, b, c, d, m.seedRoles(ctx), m.seedRoles(ctx)); err != nil {
			t.Fatal(err)
		}
		roles, err = m.Roles(ctx)
		if err != nil || len(roles) != len(StandardRoles()) {
			t.Error("roles after the update", len(roles), err)
		}
		for _, r := range roles {
			if r.Duty == "" || r.ID == "lead_developer" && !slices.Contains(r.Rights, RightAll) || r.ID == "support" && r.Saved != "tasks" {
				t.Error("old role", r)
			}
		}

		// Only a closed project can be deleted, with everything in it.
		call("pm", "DELETE", path, "", 403, nil)
		call("boss", "DELETE", path, "", 409, nil)
		call("pm", "PUT", path, `{"closed":true}`, 200, nil)
		call("boss", "DELETE", path, "", 204, nil)
		if left, err := m.logs.Find(ctx, "WHERE project = ?", p.ID); err != nil || len(left) != 0 {
			t.Error("log of a deleted project", left, err)
		}
		if left, err := m.tasks.Find(ctx, "WHERE project = ?", p.ID); err != nil || len(left) != 0 {
			t.Error("tasks of a deleted project", left, err)
		}
	})
}
