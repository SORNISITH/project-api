package projectapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
)

// CodeHeader [Public]: the secret code of the client's link; a header is not in the log and not in the history.
const CodeHeader = "X-Project-Code"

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
	in.GET("/people", m.as(Manager, m.handlePeople))
	in.PUT("/people/:one", m.as(Manager, m.handleRole))
	in.POST("", m.as(Manager, m.handleCreate))
	in.GET("/:id", m.inside(Guest, m.handleView))
	in.PUT("/:id", m.inside(Manager, m.handleChange))
	in.POST("/:id/code", m.inside(Manager, m.handleCode))
	in.PUT("/:id/team/:one", m.inside(Manager, m.handleMember))
	in.POST("/:id/tasks", m.inside(Staff, m.handleTask))
	in.PUT("/:id/tasks/:one", m.inside(Staff, m.handleTask))
	in.DELETE("/:id/tasks/:one", m.inside(Manager, m.handleDeleteTask))
	in.POST("/:id/approvals", m.inside(Manager, m.handleAsk))
	in.DELETE("/:id/approvals/:one", m.inside(Manager, m.handleTakeBack))
	in.POST("/:id/approvals/:one", m.inside(Guest, m.handleAnswer))
	in.POST("/:id/messages", m.inside(Guest, m.handleMessage))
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
		p.Code, p.Sealed = code, ""
		next(c, p)
	}
}

// as [Private]: finds the signed-in person; role Manager lets only managers in.
func (m *Module) as(role string, next func(c *gin.Context, who Person)) gin.HandlerFunc {
	return func(c *gin.Context) {
		user, _ := m.config.Auth.CurrentUser(c)
		who, err := m.Person(c.Request.Context(), user)
		if err == nil && role == Manager && who.Role != Manager {
			err = ErrRefused
		}
		if err != nil {
			m.answer(c, nil, err)
			return
		}
		next(c, who)
	}
}

// inside [Private]: lets in who has a place in the project :id and at least this role.
func (m *Module) inside(least string, next func(c *gin.Context, who Person)) gin.HandlerFunc {
	return m.as("", func(c *gin.Context, who Person) {
		role, err := m.role(c.Request.Context(), who, c.Param("id"))
		if err == nil && (least == Manager && role != Manager || least == Staff && role == Guest) {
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
func (m *Module) handlePeople(c *gin.Context, _ Person) {
	people, err := m.People(c.Request.Context())
	m.answer(c, people, err)
}

// handleRole [Route]: PUT /api/projects/people/:one
func (m *Module) handleRole(c *gin.Context, _ Person) {
	var in struct{ Role string }
	if body(c, &in) {
		m.answer(c, nil, m.SetRole(c.Request.Context(), c.Param("one"), in.Role))
	}
}

// handleCreate [Route]: POST /api/projects
func (m *Module) handleCreate(c *gin.Context, _ Person) {
	var p Project
	if body(c, &p) {
		p, err := m.Create(c.Request.Context(), p)
		m.answer(c, p, err)
	}
}

// handleView [Route]: GET /api/projects/:id
func (m *Module) handleView(c *gin.Context, who Person) {
	v, err := m.View(c.Request.Context(), c.Param("id"), who.Role)
	m.answer(c, v, err)
}

// handleChange [Route]: PUT /api/projects/:id
func (m *Module) handleChange(c *gin.Context, _ Person) {
	var in struct {
		Name, Client, Email, Summary, Stage, Due, Design, Preview, Live, Repo, CI, Note *string
		Closed                                                                          *bool
	}
	if !body(c, &in) {
		return
	}
	p, err := m.Change(c.Request.Context(), c.Param("id"), func(p *Project) error {
		for _, pair := range [][2]*string{{in.Name, &p.Name}, {in.Client, &p.Client}, {in.Email, &p.Email}, {in.Summary, &p.Summary}, {in.Stage, &p.Stage}, {in.Due, &p.Due},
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
	m.answer(c, p, err)
}

// handleCode [Route]: POST /api/projects/:id/code
func (m *Module) handleCode(c *gin.Context, _ Person) {
	code, err := m.NewCode(c.Request.Context(), c.Param("id"))
	m.answer(c, gin.H{"code": code}, err)
}

// handleMember [Route]: PUT /api/projects/:id/team/:one
func (m *Module) handleMember(c *gin.Context, _ Person) {
	var in struct{ Job string }
	if body(c, &in) {
		m.answer(c, nil, m.SetMember(c.Request.Context(), c.Param("id"), c.Param("one"), in.Job))
	}
}

// handleTask [Route]: POST /api/projects/:id/tasks  PUT /api/projects/:id/tasks/:one
func (m *Module) handleTask(c *gin.Context, _ Person) {
	t := Task{Project: c.Param("id")}
	if id := c.Param("one"); id != "" {
		var err error
		if t, err = m.Task(c.Request.Context(), t.Project, id); err != nil {
			m.answer(c, nil, err)
			return
		}
	}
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
	m.answer(c, t, err)
}

// handleDeleteTask [Route]: DELETE /api/projects/:id/tasks/:one
func (m *Module) handleDeleteTask(c *gin.Context, _ Person) {
	_, err := m.tasks.Exec(c.Request.Context(), "DELETE FROM {t} WHERE id = ? AND project = ?", c.Param("one"), c.Param("id"))
	m.answer(c, nil, err)
}

// handleAsk [Route]: POST /api/projects/:id/approvals
func (m *Module) handleAsk(c *gin.Context, _ Person) {
	var in struct{ Title, Text, Link string }
	if body(c, &in) {
		a, err := m.Ask(c.Request.Context(), c.Param("id"), Approval{Title: in.Title, Text: in.Text, Link: in.Link})
		m.answer(c, a, err)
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
