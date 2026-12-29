package projectapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	authapi "github.com/SORNISITH/auth-api"
)

// Rights of a role. A Manager has all of them, and only a Manager changes people and roles.
const (
	RightAll       = "all"       // sees every project, without it only the own ones
	RightProjects  = "projects"  // makes and changes projects
	RightTeam      = "team"      // puts people into projects
	RightCustomers = "customers" // customers and their links
	RightApprovals = "approvals" // asks the customer to approve
	RightTasks     = "tasks"     // deletes tasks; everybody in the team adds and changes them
)

// Rights [Public]: all rights, in the order of the page.
func Rights() []string {
	return []string{RightAll, RightProjects, RightTeam, RightCustomers, RightApprovals, RightTasks}
}

// Role [Public]: a role in the team with its rights.
type Role struct {
	ID     string   `json:"id" db:"id,key,size=20"`
	Name   string   `json:"name" db:"name,size=60"`
	Duty   string   `json:"duty" db:"duty,size=500"` // what this role is responsible for
	Rights []string `json:"rights" db:"-"`
	Saved  string   `json:"-" db:"rights,size=200"` // "team,customers"
	Place  int64    `json:"-" db:"place"`
}

// StandardRoles [Public]: the usual roles of a software team, saved at the first start.
func StandardRoles() []Role {
	return []Role{
		{ID: "project_manager", Name: "Project manager", Rights: Rights(), Duty: "Plans the project, the team and the dates. Speaks with the customer and gets approvals."},
		{ID: "lead_developer", Name: "Lead developer", Rights: []string{RightAll, RightTeam, RightCustomers, RightApprovals, RightTasks}, Duty: "Decides how it is built, reviews the code and divides the technical tasks."},
		{ID: "developer", Name: "Developer", Rights: []string{RightCustomers}, Duty: "Builds the features of their projects, fixes bugs and keeps the tasks up to date."},
		{ID: "designer", Name: "Designer", Rights: []string{RightApprovals}, Duty: "Draws the pages and asks the customer to approve the design."},
		{ID: "tester", Name: "Tester (QA)", Duty: "Tests every change before the release and writes a task for each bug."},
		{ID: "devops", Name: "DevOps engineer", Rights: []string{RightAll}, Duty: "Runs the servers, releases, backups and monitoring of all projects."},
		{ID: "security", Name: "Security engineer", Rights: []string{RightAll}, Duty: "Checks all projects for weak points and leads the work after an attack."},
		{ID: "sales", Name: "Sales", Rights: []string{RightProjects, RightCustomers}, Duty: "Finds customers, writes the quotation and opens the project."},
		{ID: "support", Name: "Customer support", Rights: []string{RightAll, RightCustomers}, Duty: "Answers customers after the release and passes problems to the team."},
	}
}

// May [Public]: tells if the person has a right.
func (p Person) May(right string) bool {
	return p.Role == Manager || p.Role != "" && slices.Contains(p.Rights, right)
}

// seedRoles [Private]: saves the first roles when there are none.
func (m *Module) seedRoles(ctx context.Context) error {
	all, err := m.Roles(ctx)
	if err != nil {
		return err
	}
	if len(all) > 0 {
		// Once: roles from before the duties get them, and the new roles come.
		if slices.ContainsFunc(all, func(r Role) bool { return r.Duty != "" }) || !slices.ContainsFunc(m.config.Roles, func(r Role) bool { return r.Duty != "" }) {
			return nil
		}
	}
	for i, r := range m.config.Roles {
		if at := slices.IndexFunc(all, func(one Role) bool { return one.ID == r.ID }); at >= 0 {
			old := all[at]
			if r.ID == "lead_developer" && old.Saved == "team,customers,approvals,tasks" { // the old default
				old.Saved = strings.Join(r.Rights, ",")
			}
			if _, err := m.roles.Exec(ctx, "UPDATE {t} SET duty = ?, rights = ?, place = ? WHERE id = ?", r.Duty, old.Saved, i, r.ID); err != nil {
				return err
			}
			continue
		}
		r.Saved, r.Place = strings.Join(r.Rights, ","), int64(i)
		if err := m.roles.Insert(ctx, r); err != nil {
			// Two programs start together: the other one has saved it.
			if _, found := one(m.roles.Find(ctx, "WHERE id = ?", r.ID)); found != nil {
				return err
			}
		}
	}
	return nil
}

// Roles [Public]: returns the roles, without Staff, Guest and Manager.
func (m *Module) Roles(ctx context.Context) ([]Role, error) {
	all, err := m.roles.Find(ctx, "ORDER BY place, name, id LIMIT 100")
	for i, r := range all {
		all[i].Rights = splitRights(r.Saved)
	}
	return all, err
}

// splitRights [Private]: "team,tasks" -> [team tasks].
func splitRights(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == ',' })
}

// rights [Private]: returns the rights of these roles together.
func (m *Module) rights(ctx context.Context, roles ...string) ([]string, error) {
	if slices.Contains(roles, Manager) {
		return Rights(), nil
	}
	if !slices.ContainsFunc(roles, func(role string) bool { return role != "" && role != Guest && role != Staff }) {
		return []string{}, nil
	}
	all, err := m.Roles(ctx)
	have := []string{}
	for _, right := range Rights() {
		if slices.ContainsFunc(all, func(r Role) bool { return slices.Contains(roles, r.ID) && slices.Contains(r.Rights, right) }) {
			have = append(have, right)
		}
	}
	return have, err
}

// wear [Private]: fills Roles and Role from the database row; fixed = the app itself says manager.
func (m *Module) wear(p *Person, fixed bool) {
	p.Roles = splitRights(p.Role + "," + p.More)
	if m.config.NoClientLogin {
		p.Roles = slices.DeleteFunc(p.Roles, func(role string) bool { return role == Guest })
	}
	if fixed && !slices.Contains(p.Roles, Manager) {
		p.Roles = slices.Insert(p.Roles, 0, Manager)
	}
	if p.Role = ""; len(p.Roles) > 0 {
		p.Role = p.Roles[0]
	} else {
		p.Roles = []string{}
	}
}

// SaveRole [Public]: adds a role, or changes the one with this ID; the change counts at once.
func (m *Module) SaveRole(ctx context.Context, r Role) (Role, error) {
	if err := errors.Join(clean("name", &r.Name, 60, true), clean("duty", &r.Duty, 500, false)); err != nil {
		return r, err
	}
	kept := []string{}
	for _, right := range Rights() {
		if slices.Contains(r.Rights, right) {
			kept = append(kept, right)
		}
	}
	for _, right := range r.Rights {
		if !slices.Contains(kept, right) {
			return r, bad("unknown right: " + right)
		}
	}
	r.Rights, r.Saved = kept, strings.Join(kept, ",")
	if r.ID == "" {
		r.ID, r.Place = newID()[:12], time.Now().UnixMilli()
		return r, m.roles.Insert(ctx, r)
	}
	if _, err := one(m.roles.Find(ctx, "WHERE id = ?", r.ID)); err != nil {
		return r, err
	}
	_, err := m.roles.Exec(ctx, "UPDATE {t} SET name = ?, duty = ?, rights = ? WHERE id = ?", r.Name, r.Duty, r.Saved, r.ID)
	return r, err
}

// DeleteRole [Public]: removes a role that nobody has.
func (m *Module) DeleteRole(ctx context.Context, id string) error {
	people, err := m.people.Find(ctx, "WHERE role = ? OR more_roles <> ''", id)
	if err != nil {
		return err
	}
	people = slices.DeleteFunc(people, func(p Person) bool { return !slices.Contains(splitRights(p.Role+","+p.More), id) })
	if len(people) > 0 {
		return &Error{http.StatusConflict, fmt.Sprintf("%d people have this role, give them another one first", len(people))}
	}
	n, err := m.roles.Exec(ctx, "DELETE FROM {t} WHERE id = ?", id)
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return err
}

// known [Private]: checks that a role exists.
func (m *Module) known(ctx context.Context, role string) error {
	if role == "" || role == Staff || role == Manager || role == Guest && !m.config.NoClientLogin {
		return nil
	}
	rows, err := m.roles.Find(ctx, "WHERE id = ?", role)
	if err == nil && len(rows) == 0 {
		err = bad("unknown role")
	}
	return err
}

// fixed [Private]: tells if the app itself says that a person is a manager.
func (m *Module) fixed(p Person) bool {
	return m.config.Manager(authapi.User{ID: p.ID, Username: p.Name, Email: p.Email})
}
