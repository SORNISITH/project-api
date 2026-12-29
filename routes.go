package projectapi

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
)

// CodeHeader [Public]: the secret code of the client's link; a header is not in the log and not in the history.
const CodeHeader = "X-Project-Code"

// ViewHeader [Public]: the ID of a role; a Manager sees everything like this role, and saves nothing.
const ViewHeader = "X-View-As"

// routes [Private]: mounts the routes.
func (m *Module) routes() {
	r := m.config.Router.Group(m.config.Prefix)
	client := r.Group("/client", m.config.Limit)
	client.GET("", m.byCode(m.handleClient))
	client.POST("/messages", m.byCode(m.handleClientMessage))
	client.POST("/approvals/:one", m.byCode(m.handleClientAnswer))

	in := r.Group("", m.config.Auth.RequireAuth())
	in.GET("/me", m.as("", m.handleMe))
	in.POST("/apply", m.handleApply)
	in.GET("/people", m.as(RightTeam, m.handlePeople))
	in.PUT("/people/:one", m.as(Manager, m.handleRole))
	in.POST("/roles", m.as(Manager, m.handleSaveRole))
	in.PUT("/roles/:one", m.as(Manager, m.handleSaveRole))
	in.DELETE("/roles/:one", m.as(Manager, m.handleDeleteRole))
	in.GET("/customers", m.as("", m.handleCustomers))
	in.POST("/customers", m.as(RightCustomers, m.handleSaveCustomer))
	in.PUT("/customers/:one", m.as(RightCustomers, m.handleSaveCustomer))
	in.DELETE("/customers/:one", m.as(RightCustomers, m.handleDeleteCustomer))
	in.POST("", m.as(RightProjects, m.handleCreate))
	in.GET("/:id", m.inside(Guest, m.handleView))
	in.PUT("/:id", m.inside(RightProjects, m.handleChange))
	in.DELETE("/:id", m.inside(Manager, m.handleDelete))
	in.POST("/:id/code", m.inside(RightCustomers, m.handleCode))
	in.DELETE("/:id/code", m.inside(RightCustomers, m.handleStopCode))
	in.PUT("/:id/team/:one", m.inside(RightTeam, m.handleMember))
	in.POST("/:id/tasks", m.inside(Staff, m.handleTask))
	in.PUT("/:id/tasks/:one", m.inside(Staff, m.handleTask))
	in.DELETE("/:id/tasks/:one", m.inside(RightTasks, m.handleDeleteTask))
	in.POST("/:id/approvals", m.inside(RightApprovals, m.handleAsk))
	in.DELETE("/:id/approvals/:one", m.inside(RightApprovals, m.handleTakeBack))
	in.POST("/:id/approvals/:one", m.inside(Guest, m.handleAnswer))
	in.POST("/:id/messages", m.inside(Guest, m.handleMessage))
}

// done [Private]: answers, and keeps in the log what this person did; kind "" = nothing changed.
func (m *Module) done(c *gin.Context, who Person, kind, text, value string, answer any, err error) {
	if err == nil && kind != "" {
		m.log(c.Request.Context(), c.Param("id"), who.Name, kind, text, value)
	}
	m.answer(c, answer, err)
}

// answer [Private]: writes the value, or the error.
func (m *Module) answer(c *gin.Context, value any, err error) {
	c.Header("Cache-Control", "no-store")
	var refused *Error
	switch {
	case errors.As(err, &refused):
		c.JSON(refused.Status, gin.H{"error": refused.Message})
	case err != nil:
		m.config.Logger.Error("project-api: "+c.Request.Method+" "+c.FullPath(), "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "something went wrong, try again"})
	case value == nil:
		c.Status(http.StatusNoContent)
	default:
		c.JSON(http.StatusOK, value)
	}
}

// body [Private]: reads the JSON body, or answers 400.
func body(c *gin.Context, into any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(into); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
		return false
	}
	return true
}

// byCode [Private]: finds the project of a secret link.
func (m *Module) byCode(next func(c *gin.Context, p Project)) gin.HandlerFunc {
	return func(c *gin.Context) {
		code := c.GetHeader(CodeHeader)
		if len(code) != 26 {
			m.answer(c, nil, ErrNotFound)
			return
		}
		p, err := one(m.projects.Find(c.Request.Context(), "WHERE code = ? OR code = ?", code, hashCode(code)))
		if err != nil {
			m.answer(c, nil, err)
			return
		}
		if !p.active() {
			m.answer(c, nil, &Error{http.StatusGone, "this link has ended, ask us for a new one"})
			return
		}
		p.Code, p.Sealed = code, ""
		next(c, p)
	}
}

// as [Private]: finds the signed-in person; right "" lets everybody in, Manager only managers.
func (m *Module) as(right string, next func(c *gin.Context, who Person)) gin.HandlerFunc {
	return func(c *gin.Context) {
		user, _ := m.config.Auth.CurrentUser(c)
		who, err := m.Person(c.Request.Context(), user)
		if role := c.GetHeader(ViewHeader); err == nil && role != "" && who.Role == Manager {
			if c.Request.Method != http.MethodGet {
				err = &Error{http.StatusForbidden, "you look as another role, nothing is saved"}
			} else if who.Role, who.Roles = role, []string{role}; role == Manager || role == Guest {
				err = bad("this role has no view")
			} else {
				who.Rights, err = m.rights(c.Request.Context(), role)
			}
		}
		if err == nil && right != "" && !who.May(right) {
			err = ErrRefused
		}
		if err != nil {
			m.answer(c, nil, err)
			return
		}
		next(c, who)
	}
}

// inside [Private]: lets in who has a place in the project :id and this right; Guest = everybody there, Staff = the team.
func (m *Module) inside(right string, next func(c *gin.Context, who Person)) gin.HandlerFunc {
	return m.as("", func(c *gin.Context, who Person) {
		err := m.place(c.Request.Context(), who, c.Param("id"))
		if err == nil && right != Guest && (who.Role == Guest || right != Staff && !who.May(right)) {
			err = ErrRefused
		}
		if err != nil {
			m.answer(c, nil, err)
			return
		}
		next(c, who)
	})
}

// handleClient [Route]: GET /api/projects/client
func (m *Module) handleClient(c *gin.Context, p Project) {
	v, err := m.View(c.Request.Context(), p.ID, Guest)
	m.answer(c, v, err)
}

// handleClientMessage [Route]: POST /api/projects/client/messages
func (m *Module) handleClientMessage(c *gin.Context, p Project) {
	var in struct{ Text string }
	if body(c, &in) {
		m.answer(c, nil, m.Write(c.Request.Context(), p.ID, Message{Name: clientName(p), Side: "client", Text: in.Text}))
	}
}

// handleClientAnswer [Route]: POST /api/projects/client/approvals/:one
func (m *Module) handleClientAnswer(c *gin.Context, p Project) {
	var in struct {
		Yes  *bool
		Text string
	}
	if !body(c, &in) {
		return
	}
	if in.Yes == nil {
		m.answer(c, nil, bad("yes or no?"))
		return
	}
	m.answer(c, nil, m.Answer(c.Request.Context(), p.ID, c.Param("one"), clientName(p), *in.Yes, in.Text))
}

// clientName [Private]: the name for messages from the secret link.
func clientName(p Project) string {
	if p.Client == "" {
		return "Client"
	}
	return p.Client
}

// handleMe [Route]: GET /api/projects/me
func (m *Module) handleMe(c *gin.Context, who Person) {
	d, err := m.Dashboard(c.Request.Context(), who)
	m.answer(c, d, err)
}

// handleApply [Route]: POST /api/projects/apply
func (m *Module) handleApply(c *gin.Context) {
	user, _ := m.config.Auth.CurrentUser(c)
	var in struct{ Name, Job, Skills, Link, About string }
	if body(c, &in) {
		p, err := m.Apply(c.Request.Context(), user, Person{Name: in.Name, Job: in.Job, Skills: in.Skills, Link: in.Link, About: in.About})
		m.answer(c, p, err)
	}
}

// handlePeople [Route]: GET /api/projects/people
func (m *Module) handlePeople(c *gin.Context, who Person) {
	people, err := m.People(c.Request.Context())
	if who.Role != Manager {
		// To choose somebody for a project the name is enough.
		people = slices.DeleteFunc(people, func(p Person) bool { return p.Role == "" })
		for i, p := range people {
			people[i] = Person{ID: p.ID, Name: p.Name, Role: p.Role, Roles: p.Roles}
		}
	}
	m.answer(c, people, err)
}

// handleRole [Route]: PUT /api/projects/people/:one
func (m *Module) handleRole(c *gin.Context, who Person) {
	var in struct {
		Role  string
		Roles []string
	}
	if !body(c, &in) {
		return
	}
	if in.Roles == nil {
		in.Roles = []string{in.Role}
	}
	if c.Param("one") == who.ID && !slices.Contains(in.Roles, Manager) {
		m.answer(c, nil, bad("another admin must take this away from you"))
		return
	}
	m.answer(c, nil, m.SetRoles(c.Request.Context(), c.Param("one"), in.Roles...))
}

// handleCreate [Route]: POST /api/projects
func (m *Module) handleCreate(c *gin.Context, who Person) {
	var p Project
	if !body(c, &p) {
		return
	}
	p, err := m.Create(c.Request.Context(), p)
	if err == nil && !who.May(RightAll) {
		// Without a place the project would be invisible for the person who made it.
		job := m.config.Jobs[0]
		if slices.Contains(m.config.Jobs, "lead") {
			job = "lead"
		}
		err = m.SetMember(c.Request.Context(), p.ID, who.ID, job)
	}
	m.answer(c, m.forEyes(p, who), err)
}

// handleDelete [Route]: DELETE /api/projects/:id
func (m *Module) handleDelete(c *gin.Context, _ Person) {
	m.answer(c, nil, m.Delete(c.Request.Context(), c.Param("id")))
}

// handleSaveRole [Route]: POST /api/projects/roles  PUT /api/projects/roles/:one
func (m *Module) handleSaveRole(c *gin.Context, _ Person) {
	var in struct {
		Name, Duty string
		Rights     []string
	}
	if body(c, &in) {
		r, err := m.SaveRole(c.Request.Context(), Role{ID: c.Param("one"), Name: in.Name, Duty: in.Duty, Rights: in.Rights})
		m.answer(c, r, err)
	}
}

// handleDeleteRole [Route]: DELETE /api/projects/roles/:one
func (m *Module) handleDeleteRole(c *gin.Context, _ Person) {
	m.answer(c, nil, m.DeleteRole(c.Request.Context(), c.Param("one")))
}

// handleCustomers [Route]: GET /api/projects/customers
func (m *Module) handleCustomers(c *gin.Context, who Person) {
	if !who.May(RightCustomers) && !who.May(RightProjects) {
		m.answer(c, nil, ErrRefused)
		return
	}
	all, err := m.Customers(c.Request.Context())
	if !who.May(RightCustomers) {
		// To choose a customer for a project the name is enough.
		for i, one := range all {
			all[i] = Customer{ID: one.ID, Name: one.Name, Company: one.Company}
		}
	}
	m.answer(c, all, err)
}

// handleSaveCustomer [Route]: POST /api/projects/customers  PUT /api/projects/customers/:one
func (m *Module) handleSaveCustomer(c *gin.Context, _ Person) {
	var in struct{ Name, Company, Email, Phone, Note string }
	if body(c, &in) {
		customer, err := m.SaveCustomer(c.Request.Context(), Customer{ID: c.Param("one"), Name: in.Name, Company: in.Company, Email: in.Email, Phone: in.Phone, Note: in.Note})
		m.answer(c, customer, err)
	}
}

// handleDeleteCustomer [Route]: DELETE /api/projects/customers/:one
func (m *Module) handleDeleteCustomer(c *gin.Context, _ Person) {
	m.answer(c, nil, m.DeleteCustomer(c.Request.Context(), c.Param("one")))
}

// handleView [Route]: GET /api/projects/:id
func (m *Module) handleView(c *gin.Context, who Person) {
	v, err := m.view(c.Request.Context(), c.Param("id"), who)
	m.answer(c, v, err)
}

// handleChange [Route]: PUT /api/projects/:id
func (m *Module) handleChange(c *gin.Context, who Person) {
	var in struct {
		Name, Customer, Client, Email, Summary, Stage, Due, Design, Preview, Live, Repo, CI, Note *string
		Closed                                                                                    *bool
	}
	if !body(c, &in) {
		return
	}
	var old Project
	p, err := m.Change(c.Request.Context(), c.Param("id"), func(p *Project) error {
		old = *p
		for _, pair := range [][2]*string{{in.Name, &p.Name}, {in.Customer, &p.Customer}, {in.Client, &p.Client}, {in.Email, &p.Email}, {in.Summary, &p.Summary}, {in.Stage, &p.Stage}, {in.Due, &p.Due},
			{in.Design, &p.Design}, {in.Preview, &p.Preview}, {in.Live, &p.Live}, {in.Repo, &p.Repo}, {in.CI, &p.CI}, {in.Note, &p.Note}} {
			if pair[0] != nil {
				*pair[1] = *pair[0]
			}
		}
		if in.Closed != nil {
			p.Closed = *in.Closed
		}
		return nil
	})
	kind, value := "project_changed", ""
	if old.UpdatedAt = p.UpdatedAt; p == old {
		kind = ""
	} else if p.Stage != old.Stage {
		kind, value = "stage", p.Stage
	} else if p.Closed != old.Closed {
		if kind = "opened"; p.Closed {
			kind = "closed"
		}
	}
	m.done(c, who, kind, "", value, m.forEyes(p, who), err)
}

// handleCode [Route]: POST /api/projects/:id/code
func (m *Module) handleCode(c *gin.Context, who Person) {
	var in struct{ Days int }
	if c.Request.ContentLength != 0 && !body(c, &in) {
		return
	}
	if in.Days < 0 || in.Days > 3650 {
		m.answer(c, nil, bad("days: 1 to 3650, 0 = no end"))
		return
	}
	until := time.Time{}
	if in.Days > 0 {
		until = time.Now().AddDate(0, 0, in.Days)
	}
	code, err := m.NewLink(c.Request.Context(), c.Param("id"), until)
	m.done(c, who, "link_new", "", "", gin.H{"code": code}, err)
}

// handleStopCode [Route]: DELETE /api/projects/:id/code
func (m *Module) handleStopCode(c *gin.Context, who Person) {
	m.done(c, who, "link_removed", "", "", nil, m.StopLink(c.Request.Context(), c.Param("id")))
}

// handleMember [Route]: PUT /api/projects/:id/team/:one
func (m *Module) handleMember(c *gin.Context, who Person) {
	var in struct{ Job string }
	if !body(c, &in) {
		return
	}
	err := m.SetMember(c.Request.Context(), c.Param("id"), c.Param("one"), in.Job)
	kind := "person_in"
	if in.Job == "" {
		kind = "person_out"
	}
	p, _ := one(m.people.Find(c.Request.Context(), "WHERE id = ?", c.Param("one")))
	m.done(c, who, kind, p.Name, in.Job, nil, err)
}

// handleTask [Route]: POST /api/projects/:id/tasks  PUT /api/projects/:id/tasks/:one
func (m *Module) handleTask(c *gin.Context, who Person) {
	t := Task{Project: c.Param("id")}
	if id := c.Param("one"); id != "" {
		var err error
		if t, err = m.Task(c.Request.Context(), t.Project, id); err != nil {
			m.answer(c, nil, err)
			return
		}
	}
	old := t
	var in struct {
		Title, Text, State, User, Due *string
		Hidden                        *bool
	}
	if !body(c, &in) {
		return
	}
	for _, pair := range [][2]*string{{in.Title, &t.Title}, {in.Text, &t.Text}, {in.State, &t.State}, {in.User, &t.User}, {in.Due, &t.Due}} {
		if pair[0] != nil {
			*pair[1] = *pair[0]
		}
	}
	if in.Hidden != nil {
		t.Hidden = *in.Hidden
	}
	t, err := m.SaveTask(c.Request.Context(), t)
	kind, value := "task_changed", ""
	if old.ID == "" {
		kind = "task_added"
	} else if t.State != old.State {
		kind, value = "task_state", t.State
	} else if t == old {
		kind = ""
	}
	m.done(c, who, kind, t.Title, value, t, err)
}

// handleDeleteTask [Route]: DELETE /api/projects/:id/tasks/:one
func (m *Module) handleDeleteTask(c *gin.Context, who Person) {
	t, err := m.Task(c.Request.Context(), c.Param("id"), c.Param("one"))
	if errors.Is(err, ErrNotFound) { // somebody deleted it already
		m.answer(c, nil, nil)
		return
	} else if err != nil {
		m.answer(c, nil, err)
		return
	}
	_, err = m.tasks.Exec(c.Request.Context(), "DELETE FROM {t} WHERE id = ? AND project = ?", c.Param("one"), c.Param("id"))
	m.done(c, who, "task_deleted", t.Title, "", nil, err)
}

// handleAsk [Route]: POST /api/projects/:id/approvals
func (m *Module) handleAsk(c *gin.Context, who Person) {
	var in struct{ Title, Text, Link string }
	if body(c, &in) {
		a, err := m.Ask(c.Request.Context(), c.Param("id"), Approval{Title: in.Title, Text: in.Text, Link: in.Link})
		m.done(c, who, "approval_asked", a.Title, "", a, err)
	}
}

// handleTakeBack [Route]: DELETE /api/projects/:id/approvals/:one
func (m *Module) handleTakeBack(c *gin.Context, _ Person) {
	n, err := m.approvals.Exec(c.Request.Context(), "DELETE FROM {t} WHERE id = ? AND project = ? AND state = ?", c.Param("one"), c.Param("id"), Waiting)
	if err == nil && n == 0 {
		err = &Error{http.StatusConflict, "an answered approval stays"}
	}
	m.answer(c, nil, err)
}

// handleAnswer [Route]: POST /api/projects/:id/approvals/:one
func (m *Module) handleAnswer(c *gin.Context, who Person) {
	// Only the client says yes: the team cannot approve its own work.
	if who.Role != Guest {
		m.answer(c, nil, ErrRefused)
		return
	}
	var in struct {
		Yes  *bool
		Text string
	}
	if !body(c, &in) {
		return
	}
	if in.Yes == nil {
		m.answer(c, nil, bad("yes or no?"))
		return
	}
	m.answer(c, nil, m.Answer(c.Request.Context(), c.Param("id"), c.Param("one"), who.Name, *in.Yes, in.Text))
}

// handleMessage [Route]: POST /api/projects/:id/messages
func (m *Module) handleMessage(c *gin.Context, who Person) {
	var in struct {
		Text     string
		Internal bool
	}
	if !body(c, &in) {
		return
	}
	message := Message{Name: who.Name, Side: "team", Text: in.Text, Internal: in.Internal}
	if who.Role == Guest {
		message.Side, message.Internal = "client", false
	}
	m.answer(c, nil, m.Write(c.Request.Context(), c.Param("id"), message))
}
