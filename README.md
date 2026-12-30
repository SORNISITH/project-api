# project-api: Projects with clients and a team

**[Example](https://sornisith.github.io/example/project-api)**

Clients follow their project with a secret link, approve or reject work and write comments. The team sees its projects and tasks, managers make roles with rights and give them to people. The link can have an end and can be removed. A new account has no access until a manager gives it a role, and can apply for a job.

## Configuration

```go
projects := projectapi.New(projectapi.Config{
	Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect),
	Manager: func(u authapi.User) bool { return perms.Can(u.ID, "projects", "manage") },
	UI:      projectui.New(projectui.Config{Title: "Sok Studio"}),
})
err := projects.Init()

p, err := projects.Create(ctx, projectapi.Project{Name: "Shop", Client: "Sok", Email: "user@example.com"})
link := url + "/client#" + p.Code // for the customer, without an end
code, err := projects.NewLink(ctx, p.ID, time.Now().AddDate(0, 0, 30)) // a new one for 30 days
err = projects.StopLink(ctx, p.ID)
```

### Config

| Field | Type | Default |
| --- | --- | --- |
| `DB` | `*sql.DB` | required |
| `Router` | `gin.IRouter` | none = no routes |
| `Auth` | `authapi.Authenticator` | required with `Router` |
| `Dialect` | `string` | `"sqlite"`, `"postgres"`, `"mysql"` |
| `TablePrefix` | `string` | `"nz_project_"` |
| `Prefix` | `string` | `"/api/projects"` |
| `Stages` | `[]string` | `projectapi.DefaultStages()`: new, planning, design, build, testing, launch, care |
| `Jobs` | `[]string` | `projectapi.DefaultJobs()`: developer, tester, designer, lead |
| `Roles` | `[]Role` | `projectapi.StandardRoles()`, only for the first start |
| `NoClientLogin` | `bool` | `false`; `true`: customers have no account, only the link |
| `Manager` | `func(user authapi.User) bool` | nobody; people with the role `manager` are managers too |
| `Key` | `[]byte` | none; 32+ secret bytes: the codes of the secret links are encrypted in the database, old ones at the next start |
| `OnEvent` | `func(ctx, e Event)` | none; send an email |
| `Limit` | `gin.HandlerFunc` | `guardapi.Limit(60, 60)`, for the secret link |
| `UI` | `Frontend` | none; `projectui.New(projectui.Config{})` |
| `Logger` | `*slog.Logger` | `slog.Default()` |

## Custom

```go
projectapi.Config{
	Stages: []string{"new", "build", "done"}, // the first one is for new projects
	Jobs:   []string{"developer", "writer"},
	OnEvent: func(ctx context.Context, e projectapi.Event) {
		if e.For == "client" && e.Project.Email != "" {
			sendMail(ctx, e.Project.Email, e.Project.Name, e.Text)
		}
	},
}

// auth-api: the data of a deleted account
authapi.Config{OnDelete: func(ctx context.Context, u authapi.User) error { return projects.DeleteUser(ctx, u.ID) }}
```

## Who may what

| | Customer: secret link or role `guest` | Team: every role | With a right |
| --- | --- | --- | --- |
| projects | their own | their own; name and text of new ones | `all`: every project |
| stage, tasks, approvals, messages | yes, without hidden tasks and internal messages | yes | |
| people in the project | how many for each job | names | `team`: add, take out |
| code, CI/CD, note | no | yes | |
| approve, reject | yes | no | |
| tasks | read | add, change | `tasks`: delete |
| ask for approval | no | no | `approvals` |
| make and change projects | no | no | `projects` |
| customers, their emails and links | no | no | `customers` |
| log: who did what, 200 lines | no | yes | |
| people, roles, delete a closed project | no | no | only a manager |

| Role at the first start | Rights |
| --- | --- |
| `project_manager` | all of them |
| `lead_developer` | `all`, `team`, `customers`, `approvals`, `tasks` |
| `developer` | `customers` |
| `designer` | `approvals` |
| `tester` | none |
| `devops`, `security` | `all` |
| `sales` | `projects`, `customers` |
| `support` | `all`, `customers` |

- One person can have many roles: `{"roles": ["developer", "tester"]}`, the rights of all of them count together.
- Each role has a `duty`: what it is responsible for. Older databases get the duties and the new roles once.

## API

- `projectapi.New(config Config) *Module`, `(m *Module) Init() error`
- `Create(ctx, Project) (Project, error)`, `Project(ctx, id)`, `Change(ctx, id, func(p *Project) error)`, `Delete(ctx, id) error`: only a closed one
- `NewLink(ctx, id, until time.Time) (string, error)`, `StopLink(ctx, id) error`, `NewCode(ctx, id) (string, error)`: a link without an end
- `Customers(ctx)`, `SaveCustomer(ctx, Customer) (Customer, error)`, `DeleteCustomer(ctx, id) error`: not with open projects
- `Roles(ctx)`, `SaveRole(ctx, Role) (Role, error)`, `DeleteRole(ctx, id) error`: not while somebody has it; `Rights()`, `(p Person) May(right) bool`
- `Person(ctx, user) (Person, error)`, `People(ctx)`, `Apply(ctx, user, Person)`, `SetRole(ctx, userID, role)`, `SetRoles(ctx, userID, roles...)`, `SetMember(ctx, projectID, userID, job)`, `DeleteUser(ctx, userID)`
- `SaveTask(ctx, Task) (Task, error)`, `Task(ctx, projectID, id)`
- `Ask(ctx, projectID, Approval) (Approval, error)`, `Answer(ctx, projectID, id, name, yes, text) error`, `Write(ctx, projectID, Message) error`
- `View(ctx, projectID, role) (View, error)`, `Dashboard(ctx, Person) (Dashboard, error)`

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `GET` | every path for the team, header `X-View-As: developer` | a manager sees the answer for this role; other methods answer `403`, nothing is saved |
| `GET` | `/api/projects/client`, header `X-Project-Code` | the project for the customer; `404` wrong code, `410` ended or removed |
| `POST` | `/api/projects/client/messages` `{"text": ""}` | `204` |
| `POST` | `/api/projects/client/approvals/:id` `{"yes": false, "text": "why"}` | `204`; `409` answered already |
| `GET` | `/api/projects/me` | person, projects, own tasks, new projects |
| `POST` | `/api/projects/apply` `{"name": "", "job": "developer", "skills": "", "link": "", "about": ""}` | person |
| `GET` `POST` `PUT` `DELETE` | `/api/projects/:id` `{"name": "", "customer": "id", "stage": "build", "closed": false}` | project; `POST` without ID; `409` someone else changed it, or not closed before `DELETE` |
| `POST` | `/api/projects/:id/messages` `{"text": "", "internal": true}` | `204` |
| `POST` `PUT` `DELETE` | `/api/projects/:id/tasks[/:task]` `{"title": "", "state": "todo", "user": "", "due": "", "hidden": false}` | task |
| `POST` `DELETE` | `/api/projects/:id/approvals[/:approval]` `{"title": "", "text": "", "link": ""}` | approval; `POST` with ID: the answer of a signed-in client |
| `POST` | `/api/projects/:id/code` `{"days": 30}` | `{"code": ""}`, the old link stops; `0` or no body: no end |
| `DELETE` | `/api/projects/:id/code` | `204`, the link stops |
| `GET` `POST` `PUT` `DELETE` | `/api/projects/customers[/:customer]` `{"name": "", "company": "", "email": "", "phone": "", "note": ""}` | customers / customer; `409` open projects |
| `POST` `PUT` `DELETE` | `/api/projects/roles[/:role]` `{"name": "Seller", "duty": "Finds customers.", "rights": ["projects"]}` | role; `409` somebody has it |
| `PUT` | `/api/projects/:id/team/:user` `{"job": "tester"}` | `204`; `""` takes the person out |
| `GET` `PUT` | `/api/projects/people[/:user]` `{"roles": ["developer", "tester"]}` or `{"role": "developer"}` | people / `204` |

## Limits

- Without `Key` everybody who reads the database can open the links. With another `Key` the links still work, but the team cannot copy them: make new ones.
- Who has the secret link is the client: send it only to them, make a new one when it is lost.
- Lists: 500 projects and people, 1000 customers, 100 roles, 1000 tasks, 200 approvals and messages of a project.
- `ci` is a link, the state of a build is not read.
