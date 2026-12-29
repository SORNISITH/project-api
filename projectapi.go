// Package projectapi:
//
//	projects := projectapi.New(projectapi.Config{Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect), Manager: isManager})
//	err := projects.Init()
//
// Routes: client with a secret link: /api/projects/client  signed in: /api/projects/me  /api/projects/:id  manager: /api/projects/people
// Custom: Config{Stages: []string{"new", "build", "done"}, Jobs: []string{"developer", "writer"}, OnEvent: sendMail}
package projectapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	dbtable "github.com/SORNISITH/db-table"
	guardapi "github.com/SORNISITH/guard-api"
	"github.com/SORNISITH/kit"
	"github.com/gin-gonic/gin"
)

// Fixed roles of a person, more are in Roles; "" = signed up, a manager decides.
const (
	Guest   = "guest" // a customer with an account: sees the projects they are in
	Staff   = "staff" // works on the projects they are in
	Manager = "manager"
)

// ClientJob [Public]: the job of a guest in a project.
const ClientJob = "client"

// States of a task and of an approval.
const (
	Todo, Doing, Testing, Done  = "todo", "doing", "testing", "done"
	Waiting, Approved, Rejected = "waiting", "approved", "rejected"
)

// Person [Public]: an account that opened the team page.
type Person struct {
	ID        string   `json:"id" db:"id,key,size=64"` // user ID
	Name      string   `json:"name" db:"name,size=100"`
	Email     string   `json:"email" db:"email,size=254"`
	Role      string   `json:"role" db:"role,size=20,index"` // the first of Roles: Guest, Staff, Manager, the ID of a Role or ""
	More      string   `json:"-" db:"more_roles,size=1000"`  // the other roles: "tester,devops"
	Roles     []string `json:"roles" db:"-"`                 // all roles
	Job       string   `json:"job" db:"job,size=40"`         // the job they apply for
	Skills    string   `json:"skills" db:"skills,size=500"`
	Link      string   `json:"link" db:"link,size=500"`
	About     string   `json:"about" db:"about"`
	AppliedAt int64    `json:"applied_at" db:"applied_at"` // 0 = did not apply
	CreatedAt int64    `json:"created_at" db:"created_at,index"`
	Rights    []string `json:"rights" db:"-"` // of all roles together
}

// Project [Public]: the work for one client.
type Project struct {
	ID        string `json:"id" db:"id,key,size=40"`
	Code      string `json:"code,omitempty" db:"code,size=40,unique"` // secret, for the link of the customer, "" when it has ended; needs RightCustomers; with Config.Key only its hash is in the database
	Sealed    string `json:"-" db:"sealed,size=200"`                  // the encrypted code
	Name      string `json:"name" db:"name,size=200"`
	LinkUntil int64  `json:"link_until" db:"link_until"`                     // the link works until this time, 0 = no end
	LinkOff   bool   `json:"link_off" db:"link_off"`                         // the link was removed
	Customer  string `json:"customer,omitempty" db:"customer,size=40,index"` // ID, needs RightCustomers or RightProjects
	Client    string `json:"client" db:"client,size=100"`                    // name of the customer
	Email     string `json:"email,omitempty" db:"email,size=254"`            // of the customer, needs RightCustomers
	Summary   string `json:"summary" db:"summary,size=2000"`
	Stage     string `json:"stage" db:"stage,size=40,index"` // one of Config.Stages
	Due       string `json:"due" db:"due,size=10"`           // "2026-12-31"
	Design    string `json:"design" db:"design,size=500"`
	Preview   string `json:"preview" db:"preview,size=500"`
	Live      string `json:"live" db:"live,size=500"`
	Repo      string `json:"repo,omitempty" db:"repo,size=500"` // repo, ci and note: not for the client
	CI        string `json:"ci,omitempty" db:"ci,size=500"`
	Note      string `json:"note,omitempty" db:"note"`
	Closed    bool   `json:"closed" db:"closed"`
	CreatedAt int64  `json:"created_at" db:"created_at,index"`
	UpdatedAt int64  `json:"updated_at" db:"updated_at"`
}

// Member [Public]: a person in a project.
type Member struct {
	ID      string `json:"-" db:"id,key,size=110"` // project:user
	Project string `json:"-" db:"project,size=40,index"`
	User    string `json:"user" db:"user_id,size=64,index"`
	Name    string `json:"name" db:"name,size=100"`
	Job     string `json:"job" db:"job,size=40"` // one of Config.Jobs, or ClientJob
}

// Task [Public]: one piece of work.
type Task struct {
	ID        string `json:"id" db:"id,key,size=40"`
	Project   string `json:"project" db:"project,size=40,index"`
	Title     string `json:"title" db:"title,size=200"`
	Text      string `json:"text,omitempty" db:"text"` // only for the team
	State     string `json:"state" db:"state,size=20"` // Todo, Doing, Testing, Done
	User      string `json:"user,omitempty" db:"user_id,size=64,index"`
	Due       string `json:"due" db:"due,size=10"`
	Hidden    bool   `json:"hidden,omitempty" db:"hidden"` // the client does not see it
	CreatedAt int64  `json:"created_at" db:"created_at,index"`
	DoneAt    int64  `json:"done_at" db:"done_at"` // 0 = not done, or done before this was saved
}

// Log [Public]: what somebody did in a project, only for the team.
type Log struct {
	ID        string `json:"id" db:"id,key,size=40"`
	Project   string `json:"-" db:"project,size=40,index"`
	Name      string `json:"name" db:"name,size=100"`
	Kind      string `json:"kind" db:"kind,size=20"` // "task_state", "stage", "person_in" ...
	Text      string `json:"text" db:"text,size=200"`
	Value     string `json:"value" db:"value,size=40"` // the new state, stage or job
	CreatedAt int64  `json:"created_at" db:"created_at,index"`
}

// Approval [Public]: a question for the client: yes or no.
type Approval struct {
	ID         string `json:"id" db:"id,key,size=40"`
	Project    string `json:"-" db:"project,size=40,index"`
	Title      string `json:"title" db:"title,size=200"`
	Text       string `json:"text" db:"text"`
	Link       string `json:"link" db:"link,size=500"`
	State      string `json:"state" db:"state,size=20"` // Waiting, Approved, Rejected
	Answer     string `json:"answer" db:"answer"`
	AnsweredBy string `json:"answered_by" db:"answered_by,size=100"`
	AnsweredAt int64  `json:"answered_at" db:"answered_at"`
	CreatedAt  int64  `json:"created_at" db:"created_at,index"`
}

// Message [Public]: a comment in a project.
type Message struct {
	ID        string `json:"id" db:"id,key,size=40"`
	Project   string `json:"-" db:"project,size=40,index"`
	Name      string `json:"name" db:"name,size=100"`
	Side      string `json:"side" db:"side,size=10"` // "client", "team" or "news"
	Text      string `json:"text" db:"text"`
	Internal  bool   `json:"internal,omitempty" db:"internal"` // the client does not see it
	CreatedAt int64  `json:"created_at" db:"created_at,index"`
}

// View [Public]: a project as one person may see it.
type View struct {
	Project   Project        `json:"project"`
	Role      string         `json:"role"`   // Guest, Staff or Manager
	Rights    []string       `json:"rights"` // what the viewer may do
	Stages    []string       `json:"stages"`
	Workers   map[string]int `json:"workers"` // {"developer": 2, "tester": 1}
	Team      []Member       `json:"team"`    // names, not for the client
	Tasks     []Task         `json:"tasks"`
	Approvals []Approval     `json:"approvals"`
	Messages  []Message      `json:"messages"` // newest first, 200 at most
	Log       []Log          `json:"log"`      // newest first, 200 at most, not for the client
}

// Dashboard [Public]: the start page of a signed-in person.
type Dashboard struct {
	Me       Person    `json:"me"`
	Jobs     []string  `json:"jobs"`
	Stages   []string  `json:"stages"`
	Roles    []Role    `json:"roles"`
	Guests   bool      `json:"guests"` // customers may have an account
	Projects []Project `json:"projects"`
	Incoming []Project `json:"incoming"` // new projects without a team place for this person
	Tasks    []Task    `json:"tasks"`    // open tasks of this person
	Waiting  int       `json:"waiting"`  // people without a role, for managers
}

// Event [Public]: something the other side should know.
type Event struct {
	Kind    string  // "stage", "approval", "answer", "message", "apply"
	For     string  // "client" or "team"
	Project Project // empty for "apply"
	Text    string
}

// Frontend [Interface]: mounts the pages.
type Frontend interface {
	Mount(router gin.IRouter, api string) error
}

// Config [Public]: settings and dependencies.
type Config struct {
	Router        gin.IRouter                        // r, or nil -> no routes
	Auth          authapi.Authenticator              // required with Router
	DB            *sql.DB                            // required
	Dialect       string                             // "sqlite" (default) | "postgres" | "mysql"
	TablePrefix   string                             // "nz_project_" (default)
	Prefix        string                             // "/api/projects" (default)
	Stages        []string                           // projectapi.DefaultStages() (default), the first one is for new projects
	Jobs          []string                           // projectapi.DefaultJobs() (default)
	Roles         []Role                             // projectapi.StandardRoles() (default), only for the first start; change them on the page
	NoClientLogin bool                               // true: no account for customers, only the link
	Manager       func(user authapi.User) bool       // func(u authapi.User) bool { return perms.Can(u.ID, "projects", "manage") }; use only the ID
	Key           []byte                             // 32+ secret bytes, kit.Key: encrypts the codes of the secret links; nil -> readable in the database
	OnEvent       func(ctx context.Context, e Event) // send an email
	Limit         gin.HandlerFunc                    // guardapi.Limit(60, 60) (default), for the secret link
	UI            Frontend                           // projectui.New(projectui.Config{}), or nil -> no pages
	Logger        *slog.Logger                       // slog.Default() (default)
}

// Module [Public]: saves projects, tasks, approvals and messages.
type Module struct {
	config    Config
	people    dbtable.Table[Person]
	projects  dbtable.Table[Project]
	members   dbtable.Table[Member]
	tasks     dbtable.Table[Task]
	approvals dbtable.Table[Approval]
	messages  dbtable.Table[Message]
	customers dbtable.Table[Customer]
	roles     dbtable.Table[Role]
	logs      dbtable.Table[Log]
}

// Error [Public]: a message for the user with its HTTP status.
type Error struct {
	Status  int
	Message string
}

// Error [Public]: returns the message.
func (e *Error) Error() string { return e.Message }

var (
	ErrNotFound error = &Error{http.StatusNotFound, "not found"}
	ErrRefused  error = &Error{http.StatusForbidden, "you are not allowed to do this"}
)

// DefaultStages [Public]: the way of a project.
func DefaultStages() []string {
	return []string{"new", "planning", "design", "build", "testing", "launch", "care"}
}

// DefaultJobs [Public]: jobs in a project.
func DefaultJobs() []string {
	return []string{"developer", "tester", "designer", "lead", "devops", "security"}
}

// New [Public]: creates the module.
func New(config Config) *Module {
	if config.Dialect == "" {
		config.Dialect = "sqlite"
	}
	if config.TablePrefix == "" {
		config.TablePrefix = "nz_project_"
	}
	if config.Prefix == "" {
		config.Prefix = "/api/projects"
	}
	if len(config.Stages) == 0 {
		config.Stages = DefaultStages()
	}
	if len(config.Jobs) == 0 {
		config.Jobs = DefaultJobs()
	}
	if config.Roles == nil {
		config.Roles = StandardRoles()
	}
	if config.Manager == nil {
		config.Manager = func(authapi.User) bool { return false }
	}
	if config.Limit == nil {
		config.Limit = guardapi.Limit(60, 60)
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	m := &Module{config: config}
	m.people = table[Person](config, "people")
	m.projects = table[Project](config, "projects")
	m.members = table[Member](config, "members")
	m.tasks = table[Task](config, "tasks")
	m.approvals = table[Approval](config, "approvals")
	m.messages = table[Message](config, "messages")
	m.customers = table[Customer](config, "customers")
	m.roles = table[Role](config, "roles")
	m.logs = table[Log](config, "log")
	return m
}

// table [Private]: returns one table of the module.
func table[T any](c Config, name string) dbtable.Table[T] {
	return dbtable.Table[T]{DB: c.DB, Dialect: c.Dialect, Name: c.TablePrefix + name}
}

// Init [Public]: creates the tables and mounts the routes.
func (m *Module) Init() error {
	c := m.config
	if c.DB == nil {
		return errors.New("project-api: DB is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := errors.Join(m.people.Sync(ctx), m.projects.Sync(ctx), m.members.Sync(ctx), m.tasks.Sync(ctx), m.approvals.Sync(ctx), m.messages.Sync(ctx), m.customers.Sync(ctx), m.roles.Sync(ctx), m.logs.Sync(ctx)); err != nil {
		return fmt.Errorf("project-api: %w", err)
	}
	if err := m.seedRoles(ctx); err != nil {
		return fmt.Errorf("project-api: first roles: %w", err)
	}
	if err := m.sealOld(ctx); err != nil {
		return fmt.Errorf("project-api: encrypt the links: %w", err)
	}
	if c.Router == nil {
		return nil
	}
	if c.Auth == nil {
		return errors.New("project-api: Auth is required")
	}
	m.routes()
	if c.UI != nil {
		return c.UI.Mount(c.Router, c.Prefix)
	}
	return nil
}

// one [Private]: returns the first row, or ErrNotFound.
func one[T any](rows []T, err error) (T, error) {
	var row T
	if err == nil && len(rows) == 0 {
		err = ErrNotFound
	}
	if err == nil {
		row = rows[0]
	}
	return row, err
}

// newID [Private]: returns 26 random letters, nobody can guess them.
func newID() string { return strings.ToLower(rand.Text()) }

// bad [Private]: a wrong input.
func bad(text string) error { return &Error{http.StatusBadRequest, text} }

// clean [Private]: removes spaces around the text and letters that databases refuse, and checks its length.
func clean(name string, text *string, size int, required bool) error {
	var err error
	if *text, err = kit.Text(*text, size); err != nil {
		return bad(name + ": " + err.Error())
	}
	if required && *text == "" {
		return bad(name + " is required")
	}
	return nil
}

// link [Private]: checks a web address, "" is allowed; "javascript:" would run in the page.
func link(name string, text *string) error {
	if err := clean(name, text, 500, false); err != nil {
		return err
	}
	if *text != "" && !strings.HasPrefix(*text, "https://") && !strings.HasPrefix(*text, "http://") {
		return bad(name + ": a link starts with https://")
	}
	return nil
}

// day [Private]: checks a day like "2026-12-31", "" is allowed.
func day(text string) error {
	if _, err := time.Parse(time.DateOnly, text); text != "" && err != nil {
		return bad("use a day like 2026-12-31")
	}
	return nil
}

// tell [Private]: gives an event to the app.
func (m *Module) tell(ctx context.Context, e Event) {
	if m.config.OnEvent != nil {
		m.config.OnEvent(context.WithoutCancel(ctx), e)
	}
}

// Person [Public]: returns the person of an account, a new one has no role.
func (m *Module) Person(ctx context.Context, user authapi.User) (Person, error) {
	p, err := one(m.people.Find(ctx, "WHERE id = ?", user.ID))
	if errors.Is(err, ErrNotFound) {
		p = Person{ID: user.ID, Name: user.Username, Email: user.ContactEmail(), CreatedAt: time.Now().UnixMilli()}
		if err = clean("name", &p.Name, 100, true); err != nil {
			p.Name, err = "Someone", nil
		}
		if failed := m.people.Insert(ctx, p); failed != nil {
			// Two first requests at the same time: the other one has saved it.
			if p, err = one(m.people.Find(ctx, "WHERE id = ?", user.ID)); err != nil {
				return p, failed
			}
		}
	}
	if err != nil {
		return p, err
	}
	m.wear(&p, m.config.Manager(user))
	p.Rights, err = m.rights(ctx, p.Roles...)
	return p, err
}

// Apply [Public]: saves that a person wants to work here.
func (m *Module) Apply(ctx context.Context, user authapi.User, in Person) (Person, error) {
	p, err := m.Person(ctx, user)
	if err != nil {
		return p, err
	}
	if p.Role != "" {
		return p, bad("you have a role already")
	}
	if err := errors.Join(clean("name", &in.Name, 100, true), clean("skills", &in.Skills, 500, true), clean("about", &in.About, 3000, false), link("link", &in.Link)); err != nil {
		return p, err
	}
	if !slices.Contains(m.config.Jobs, in.Job) {
		return p, bad("choose a job")
	}
	first := p.AppliedAt == 0
	p.Name, p.Job, p.Skills, p.Link, p.About, p.AppliedAt = in.Name, in.Job, in.Skills, in.Link, in.About, time.Now().UnixMilli()
	if _, err := m.people.Exec(ctx, "UPDATE {t} SET name = ?, job = ?, skills = ?, link = ?, about = ?, applied_at = ? WHERE id = ?", p.Name, p.Job, p.Skills, p.Link, p.About, p.AppliedAt, p.ID); err != nil {
		return p, err
	}
	if first {
		m.tell(ctx, Event{Kind: "apply", For: "team", Text: p.Name + " applies as " + p.Job + ": " + p.Skills})
	}
	return p, nil
}

// People [Public]: returns 500 people at most, those without a role first.
func (m *Module) People(ctx context.Context) ([]Person, error) {
	all, err := m.people.Find(ctx, "ORDER BY CASE WHEN role = '' THEN 0 ELSE 1 END, applied_at DESC, created_at DESC, id LIMIT 500")
	for i, p := range all {
		m.wear(&all[i], m.fixed(p))
	}
	return all, err
}

// SetRole [Public]: gives a person this one role, "" takes all away; the change counts at once.
func (m *Module) SetRole(ctx context.Context, userID, role string) error {
	return m.SetRoles(ctx, userID, role)
}

// SetRoles [Public]: gives a person these roles, the rights of all of them count together; none takes the access away.
func (m *Module) SetRoles(ctx context.Context, userID string, roles ...string) error {
	kept := []string{}
	for _, role := range roles {
		if err := m.known(ctx, role); err != nil {
			return err
		}
		if role != "" && !slices.Contains(kept, role) {
			kept = append(kept, role)
		}
	}
	if len(kept) > 1 {
		if slices.Contains(kept, Guest) {
			return bad("a client cannot have other roles")
		}
		if len(kept) > 20 {
			return bad("20 roles at most")
		}
		kept = slices.DeleteFunc(kept, func(role string) bool { return role == Staff })
	}
	p, err := one(m.people.Find(ctx, "WHERE id = ?", userID))
	if err != nil {
		return err
	}
	if m.fixed(p) {
		if !slices.Contains(kept, Manager) {
			return bad("the settings of the app make this person a manager")
		}
		kept = slices.DeleteFunc(kept, func(role string) bool { return role == Manager })
	} else if i := slices.Index(kept, Manager); i > 0 {
		kept = slices.Insert(slices.Delete(kept, i, i+1), 0, Manager)
	}
	role, more := "", ""
	if len(kept) > 0 {
		role, more = kept[0], strings.Join(kept[1:], ",")
	}
	return dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		// A client who becomes staff, or the other way round, must not keep the places of the old role.
		if (p.Role == Guest) != (role == Guest) {
			if _, err := m.members.In(tx).Exec(ctx, "DELETE FROM {t} WHERE user_id = ?", userID); err != nil {
				return err
			}
		}
		_, err := m.people.In(tx).Exec(ctx, "UPDATE {t} SET role = ?, more_roles = ? WHERE id = ?", role, more, userID)
		return err
	})
}

// DeleteUser [Public]: removes the data of a deleted account; its messages stay with the project.
func (m *Module) DeleteUser(ctx context.Context, userID string) error {
	return dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		_, a := m.members.In(tx).Exec(ctx, "DELETE FROM {t} WHERE user_id = ?", userID)
		_, b := m.tasks.In(tx).Exec(ctx, "UPDATE {t} SET user_id = '' WHERE user_id = ?", userID)
		_, c := m.people.In(tx).Exec(ctx, "DELETE FROM {t} WHERE id = ?", userID)
		return errors.Join(a, b, c)
	})
}

// check [Private]: cleans and checks a project.
func (m *Module) check(p *Project) error {
	if err := errors.Join(clean("name", &p.Name, 200, true), clean("client", &p.Client, 100, false), clean("email", &p.Email, 254, false), clean("summary", &p.Summary, 2000, false), clean("note", &p.Note, 5000, false),
		link("design", &p.Design), link("preview", &p.Preview), link("live", &p.Live), link("repo", &p.Repo), link("ci", &p.CI), day(p.Due)); err != nil {
		return err
	}
	if !slices.Contains(m.config.Stages, p.Stage) {
		return bad("unknown stage, use: " + strings.Join(m.config.Stages, ", "))
	}
	return nil
}

// Create [Public]: saves a new project in the first stage; Client and Email without Customer add the customer.
func (m *Module) Create(ctx context.Context, p Project) (Project, error) {
	p.ID, p.Code, p.Closed, p.LinkOff, p.CreatedAt = newID(), newID(), false, false, time.Now().UnixMilli()
	p.UpdatedAt = p.CreatedAt
	if p.Stage == "" {
		p.Stage = m.config.Stages[0]
	}
	if err := errors.Join(m.useCustomer(ctx, &p), m.check(&p)); err != nil {
		return p, err
	}
	if p.Customer == "" {
		if err := m.newCustomer(ctx, &p); err != nil {
			return p, err
		}
	}
	row := p
	row.Code, row.Sealed = m.seal(p.ID, p.Code)
	return p, m.projects.Insert(ctx, row)
}

// Project [Public]: returns a project with its secret code; the code is empty when the link has ended, or when Config.Key is another one now.
func (m *Module) Project(ctx context.Context, id string) (Project, error) {
	p, err := one(m.projects.Find(ctx, "WHERE id = ?", id))
	p.Code, p.Sealed = m.unseal(p), ""
	if !p.active() {
		p.Code = ""
	}
	return p, err
}

// Change [Public]: changes a project; a new stage is news for the client.
func (m *Module) Change(ctx context.Context, id string, change func(p *Project) error) (Project, error) {
	old, err := m.Project(ctx, id)
	if err != nil {
		return old, err
	}
	p := old
	if err := change(&p); err != nil {
		return old, err
	}
	if err := errors.Join(m.useCustomer(ctx, &p), m.check(&p)); err != nil {
		return old, err
	}
	p.LinkUntil, p.LinkOff = old.LinkUntil, old.LinkOff
	// the customer from before must not see the work for the next one
	if old.Customer != "" && p.Customer != old.Customer {
		p.LinkOff, old.Code = true, ""
		if p.Customer == "" { // no email to the one from before
			p.Client, p.Email = "", ""
		}
	}
	p.ID, p.Code, p.CreatedAt, p.UpdatedAt = old.ID, old.Code, old.CreatedAt, max(time.Now().UnixMilli(), old.UpdatedAt+1)
	// updated_at guards the row: two people who change it together do not lose a change.
	n, err := m.projects.Exec(ctx, "UPDATE {t} SET name = ?, customer = ?, link_off = ?, client = ?, email = ?, summary = ?, stage = ?, due = ?, design = ?, preview = ?, live = ?, repo = ?, ci = ?, note = ?, closed = ?, updated_at = ? WHERE id = ? AND updated_at = ?",
		p.Name, p.Customer, p.LinkOff, p.Client, p.Email, p.Summary, p.Stage, p.Due, p.Design, p.Preview, p.Live, p.Repo, p.CI, p.Note, p.Closed, p.UpdatedAt, old.ID, old.UpdatedAt)
	if err != nil {
		return old, err
	}
	if n == 0 {
		return old, &Error{http.StatusConflict, "someone else changed it, load it again"}
	}
	if p.Stage != old.Stage {
		if err := m.write(ctx, p, Message{Side: "news", Text: p.Stage}); err != nil {
			return p, err
		}
		m.tell(ctx, Event{Kind: "stage", For: "client", Project: p, Text: p.Stage})
	}
	return p, nil
}

// NewCode [Public]: makes a new secret link without an end, the old one stops working.
func (m *Module) NewCode(ctx context.Context, id string) (string, error) {
	return m.NewLink(ctx, id, time.Time{})
}

// SetMember [Public]: gives a person a job in a project, "" takes the person out.
func (m *Module) SetMember(ctx context.Context, projectID, userID, job string) error {
	if _, err := m.Project(ctx, projectID); err != nil {
		return err
	}
	if job == "" {
		return dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
			_, a := m.members.In(tx).Exec(ctx, "DELETE FROM {t} WHERE id = ?", projectID+":"+userID)
			_, b := m.tasks.In(tx).Exec(ctx, "UPDATE {t} SET user_id = '' WHERE project = ? AND user_id = ?", projectID, userID)
			return errors.Join(a, b)
		})
	}
	p, err := one(m.people.Find(ctx, "WHERE id = ?", userID))
	if err != nil {
		return err
	}
	if p.Role == Guest && m.config.NoClientLogin {
		p.Role = ""
	}
	if p.Role == Guest {
		job = ClientJob
	} else if p.Role == "" && !m.fixed(p) {
		return bad("give this person a role first")
	} else if !slices.Contains(m.config.Jobs, job) {
		return bad("unknown job, use: " + strings.Join(m.config.Jobs, ", "))
	}
	return dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		members := m.members.In(tx)
		if _, err := members.Exec(ctx, "DELETE FROM {t} WHERE id = ?", projectID+":"+userID); err != nil {
			return err
		}
		return members.Insert(ctx, Member{ID: projectID + ":" + userID, Project: projectID, User: userID, Name: p.Name, Job: job})
	})
}

// SaveTask [Public]: adds a task, or changes the one with this ID.
func (m *Module) SaveTask(ctx context.Context, t Task) (Task, error) {
	if t.State == "" {
		t.State = Todo
	}
	if err := errors.Join(clean("title", &t.Title, 200, true), clean("text", &t.Text, 5000, false), day(t.Due)); err != nil {
		return t, err
	}
	if !slices.Contains([]string{Todo, Doing, Testing, Done}, t.State) {
		return t, bad("unknown state")
	}
	if t.User != "" {
		if member, err := one(m.members.Find(ctx, "WHERE id = ?", t.Project+":"+t.User)); errors.Is(err, ErrNotFound) || member.Job == ClientJob {
			return t, bad("this person is not in the team of the project")
		} else if err != nil {
			return t, err
		}
	}
	if t.ID == "" {
		t.ID, t.CreatedAt, t.DoneAt = newID(), time.Now().UnixMilli(), 0
		if t.State == Done {
			t.DoneAt = t.CreatedAt
		}
		return t, m.tasks.Insert(ctx, t)
	}
	// done_at comes first: MySQL changes the columns from left to right
	if _, err := m.tasks.Exec(ctx, "UPDATE {t} SET done_at = CASE WHEN ? <> 'done' THEN 0 WHEN state <> 'done' THEN ? ELSE done_at END, title = ?, text = ?, state = ?, user_id = ?, due = ?, hidden = ? WHERE id = ? AND project = ?", t.State, time.Now().UnixMilli(), t.Title, t.Text, t.State, t.User, t.Due, t.Hidden, t.ID, t.Project); err != nil {
		return t, err
	}
	return m.Task(ctx, t.Project, t.ID)
}

// Task [Public]: returns one task of a project.
func (m *Module) Task(ctx context.Context, projectID, id string) (Task, error) {
	return one(m.tasks.Find(ctx, "WHERE id = ? AND project = ?", id, projectID))
}

// Ask [Public]: asks the client to approve something.
func (m *Module) Ask(ctx context.Context, projectID string, a Approval) (Approval, error) {
	if err := errors.Join(clean("title", &a.Title, 200, true), clean("text", &a.Text, 5000, false), link("link", &a.Link)); err != nil {
		return a, err
	}
	p, err := m.Project(ctx, projectID)
	if err != nil {
		return a, err
	}
	a = Approval{ID: newID(), Project: p.ID, Title: a.Title, Text: a.Text, Link: a.Link, State: Waiting, CreatedAt: time.Now().UnixMilli()}
	if err := m.approvals.Insert(ctx, a); err != nil {
		return a, err
	}
	m.tell(ctx, Event{Kind: "approval", For: "client", Project: p, Text: a.Title})
	return a, nil
}

// Answer [Public]: saves yes or no of the client, once; a no needs a reason.
func (m *Module) Answer(ctx context.Context, projectID, id, name string, yes bool, text string) error {
	if err := clean("comment", &text, 5000, !yes); err != nil {
		return err
	}
	p, err := m.Project(ctx, projectID)
	if err != nil {
		return err
	}
	a, err := one(m.approvals.Find(ctx, "WHERE id = ? AND project = ?", id, projectID))
	if err != nil {
		return err
	}
	state := Rejected
	if yes {
		state = Approved
	}
	n, err := m.approvals.Exec(ctx, "UPDATE {t} SET state = ?, answer = ?, answered_by = ?, answered_at = ? WHERE id = ? AND state = ?", state, text, name, time.Now().UnixMilli(), id, Waiting)
	if err != nil {
		return err
	}
	if n == 0 {
		return &Error{http.StatusConflict, "this is answered already"}
	}
	m.log(ctx, p.ID, name, state, a.Title, "")
	m.tell(ctx, Event{Kind: "answer", For: "team", Project: p, Text: state + ": " + a.Title + "\n" + text})
	return nil
}

// Write [Public]: saves a message and tells the other side.
func (m *Module) Write(ctx context.Context, projectID string, message Message) error {
	if err := clean("message", &message.Text, 5000, true); err != nil {
		return err
	}
	p, err := m.Project(ctx, projectID)
	if err != nil {
		return err
	}
	if err := m.write(ctx, p, message); err != nil || message.Internal {
		return err
	}
	to := "client"
	if message.Side == "client" {
		to = "team"
	}
	m.tell(ctx, Event{Kind: "message", For: to, Project: p, Text: message.Name + ": " + message.Text})
	return nil
}

// write [Private]: saves a message.
func (m *Module) write(ctx context.Context, p Project, message Message) error {
	message.ID, message.Project, message.CreatedAt = newID(), p.ID, time.Now().UnixMilli()
	return m.messages.Insert(ctx, message)
}

// log [Private]: keeps what somebody did; the work is saved already, so a problem here stops nothing.
func (m *Module) log(ctx context.Context, projectID, name, kind, text, value string) {
	if err := m.logs.Insert(ctx, Log{ID: newID(), Project: projectID, Name: name, Kind: kind, Text: text, Value: value, CreatedAt: time.Now().UnixMilli()}); err != nil {
		m.config.Logger.Error("project log", "error", err)
	}
}

// place [Private]: checks that a person may see a project; ErrNotFound for everybody else.
func (m *Module) place(ctx context.Context, who Person, projectID string) error {
	if who.May(RightAll) {
		return nil
	}
	if who.Role == "" {
		return ErrNotFound
	}
	_, err := one(m.members.Find(ctx, "WHERE id = ?", projectID+":"+who.ID))
	return err
}

// View [Public]: returns a project for a role: a Guest gets no names, no code links and nothing internal.
func (m *Module) View(ctx context.Context, projectID, role string) (View, error) {
	rights, err := m.rights(ctx, role)
	if err != nil {
		return View{}, err
	}
	return m.view(ctx, projectID, Person{Role: role, Rights: rights})
}

// view [Private]: returns a project for a person.
func (m *Module) view(ctx context.Context, projectID string, who Person) (View, error) {
	p, err := m.Project(ctx, projectID)
	if err != nil {
		return View{}, err
	}
	role := who.Role
	v := View{Role: role, Rights: who.Rights, Stages: m.config.Stages, Workers: map[string]int{}}
	if role != Guest && role != Manager {
		v.Role = Staff
	}
	// The database leaves out what the client must not see.
	hidden, internal := "", ""
	if role == Guest {
		hidden, internal = " AND hidden = FALSE", " AND internal = FALSE"
	}
	team, a := m.members.Find(ctx, "WHERE project = ? ORDER BY job, name, id", p.ID)
	tasks, b := m.tasks.Find(ctx, "WHERE project = ?"+hidden+" ORDER BY created_at, id LIMIT 1000", p.ID)
	approvals, c := m.approvals.Find(ctx, "WHERE project = ? ORDER BY created_at DESC, id LIMIT 200", p.ID)
	messages, d := m.messages.Find(ctx, "WHERE project = ?"+internal+" ORDER BY created_at DESC, id LIMIT 200", p.ID)
	if err := errors.Join(a, b, c, d); err != nil {
		return v, err
	}
	for _, one := range team {
		if one.Job != ClientJob {
			v.Workers[one.Job]++
		}
	}
	p = m.forEyes(p, who)
	if role == Guest {
		p.Repo, p.CI, p.Note, team = "", "", "", nil
		for i := range tasks {
			tasks[i].Text, tasks[i].User = "", ""
		}
	}
	if role != Guest {
		if v.Log, err = m.logs.Find(ctx, "WHERE project = ? ORDER BY created_at DESC, id LIMIT 200", p.ID); err != nil {
			return v, err
		}
	}
	v.Project, v.Team, v.Tasks, v.Approvals, v.Messages = p, team, tasks, approvals, messages
	return v, nil
}

// forEyes [Private]: takes out what only people with a right see.
func (m *Module) forEyes(p Project, who Person) Project {
	if !who.May(RightCustomers) {
		p.Code, p.Email = "", ""
		if !who.May(RightProjects) {
			p.Customer = ""
		}
	}
	return p
}

// Dashboard [Public]: returns the projects and open tasks of a person; without a role nothing but the person.
func (m *Module) Dashboard(ctx context.Context, who Person) (Dashboard, error) {
	d := Dashboard{Me: who, Jobs: m.config.Jobs, Stages: m.config.Stages, Roles: []Role{}, Guests: !m.config.NoClientLogin, Projects: []Project{}, Incoming: []Project{}, Tasks: []Task{}}
	if who.Role == "" {
		return d, nil
	}
	const order = " ORDER BY closed, updated_at DESC, id LIMIT 500"
	mine := "id IN (SELECT project FROM " + m.members.Name + " WHERE user_id = ?)"
	var err error
	if who.Role != Guest {
		if d.Roles, err = m.Roles(ctx); err != nil {
			return d, err
		}
	}
	if who.May(RightAll) {
		d.Projects, err = m.projects.Find(ctx, order)
	} else {
		d.Projects, err = m.projects.Find(ctx, "WHERE "+mine+order, who.ID)
	}
	if err != nil {
		return d, err
	}
	if who.Role != Guest && !who.May(RightAll) {
		if d.Incoming, err = m.projects.Find(ctx, "WHERE stage = ? AND closed = FALSE AND NOT "+mine+order, m.config.Stages[0], who.ID); err != nil {
			return d, err
		}
		// Only what helps to decide: no client, no links.
		for i, p := range d.Incoming {
			d.Incoming[i] = Project{ID: p.ID, Name: p.Name, Summary: p.Summary, Stage: p.Stage, Due: p.Due, CreatedAt: p.CreatedAt}
		}
	}
	for i := range d.Projects {
		d.Projects[i] = m.forEyes(d.Projects[i], who)
		d.Projects[i].Code = ""
		if who.Role == Guest {
			d.Projects[i].Repo, d.Projects[i].CI, d.Projects[i].Note = "", "", ""
		}
	}
	if who.Role != Guest {
		if d.Tasks, err = m.tasks.Find(ctx, "WHERE user_id = ? AND state <> ? AND project IN (SELECT id FROM "+m.projects.Name+" WHERE closed = FALSE) ORDER BY CASE WHEN due = '' THEN 1 ELSE 0 END, due, created_at LIMIT 200", who.ID, Done); err != nil {
			return d, err
		}
	}
	if who.Role == Manager {
		waiting, err := m.people.Find(ctx, "WHERE role = '' AND applied_at > 0 LIMIT 500")
		if err != nil {
			return d, err
		}
		d.Waiting = len(waiting)
	}
	return d, nil
}
