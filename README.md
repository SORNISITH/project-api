# project-api: Projects with clients and a team

Clients follow their project with a secret link, approve or reject work and write comments. The team sees its projects and tasks, managers give roles and places. A new account has no access until a manager gives it a role, and can apply for a job.

## Configuration

```go
projects := projectapi.New(projectapi.Config{
	Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect),
	Manager: func(u authapi.User) bool { return perms.Can(u.ID, "projects", "manage") },
	UI:      projectui.New(projectui.Config{Title: "Sok Studio"}),
})
err := projects.Init()

p, err := projects.Create(ctx, projectapi.Project{Name: "Shop", Client: "Sok", Email: "user@example.com"})
link := url + "/client#" + p.Code // for the client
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

## Who sees what

| | client: secret link or role `guest` | `staff` | `manager` |
| --- | --- | --- | --- |
| projects | their own | their own; name and text of new ones | all |
| stage, tasks, approvals, messages | yes, without hidden tasks and internal messages | yes | yes |
| team | how many people for each job | names | names |
| code, CI/CD, note | no | yes | yes |
| approve, reject | yes | no | no |
| tasks | read | add, change | add, change, delete |
| project, team, roles, approvals, secret link | no | no | yes |

## API

- `projectapi.New(config Config) *Module`, `(m *Module) Init() error`
- `Create(ctx, Project) (Project, error)`, `Project(ctx, id)`, `Change(ctx, id, func(p *Project) error)`, `NewCode(ctx, id) (string, error)`
- `Person(ctx, user) (Person, error)`, `People(ctx)`, `Apply(ctx, user, Person)`, `SetRole(ctx, userID, role)`, `SetMember(ctx, projectID, userID, job)`, `DeleteUser(ctx, userID)`
- `SaveTask(ctx, Task) (Task, error)`, `Task(ctx, projectID, id)`
- `Ask(ctx, projectID, Approval) (Approval, error)`, `Answer(ctx, projectID, id, name, yes, text) error`, `Write(ctx, projectID, Message) error`
- `View(ctx, projectID, role) (View, error)`, `Dashboard(ctx, Person) (Dashboard, error)`

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `GET` | `/api/projects/client`, header `X-Project-Code` | the project for the client |
| `POST` | `/api/projects/client/messages` `{"text": ""}` | `204` |
| `POST` | `/api/projects/client/approvals/:id` `{"yes": false, "text": "why"}` | `204`; `409` answered already |
| `GET` | `/api/projects/me` | person, projects, own tasks, new projects |
| `POST` | `/api/projects/apply` `{"name": "", "job": "developer", "skills": "", "link": "", "about": ""}` | person |
| `GET` `POST` `PUT` | `/api/projects/:id` | project; `POST` without ID; `409` someone else changed it |
| `POST` | `/api/projects/:id/messages` `{"text": "", "internal": true}` | `204` |
| `POST` `PUT` `DELETE` | `/api/projects/:id/tasks[/:task]` `{"title": "", "state": "todo", "user": "", "due": "", "hidden": false}` | task |
| `POST` `DELETE` | `/api/projects/:id/approvals[/:approval]` `{"title": "", "text": "", "link": ""}` | approval; `POST` with ID: the answer of a signed-in client |
| `POST` | `/api/projects/:id/code` | `{"code": ""}`, the old link stops |
| `PUT` | `/api/projects/:id/team/:user` `{"job": "tester"}` | `204`; `""` takes the person out |
| `GET` `PUT` | `/api/projects/people[/:user]` `{"role": "staff"}` | people / `204` |

## Limits

- Without `Key` everybody who reads the database can open the links. With another `Key` the links still work, but the team cannot copy them: make new ones.
- Who has the secret link is the client: send it only to them, make a new one when it is lost.
- The secret code is readable in the database.
- Lists: 500 projects and people, 1000 tasks, 200 approvals and messages of a project.
- `ci` is a link, the state of a build is not read.
