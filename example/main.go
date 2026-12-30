// Demo of project-api: go run ./example, then open http://127.0.0.1:8125
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"html/template"
	"log"
	"net/http"

	authapi "github.com/SORNISITH/auth-api"
	projectapi "github.com/SORNISITH/project-api"
	themeui "github.com/SORNISITH/theme-ui"
	"github.com/gin-gonic/gin"
	_ "modernc.org/sqlite"
)

//go:embed index.html
var pageText string

var page = template.Must(template.New("page").Parse(pageText))

// demoAuth [Private]: everyone is the user "demo", never use it in a real app.
type demoAuth struct{}

func (demoAuth) CurrentUser(*gin.Context) (authapi.User, bool) {
	return authapi.User{ID: "demo", Email: "demo@example.com", Username: "demo"}, true
}
func (demoAuth) InjectUser() gin.HandlerFunc  { return func(*gin.Context) {} }
func (demoAuth) RequireAuth() gin.HandlerFunc { return func(*gin.Context) {} }

// check [Private]: stops the demo on a setup error.
func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	check(err)
	db.SetMaxOpenConns(1)
	r := gin.New()
	check(themeui.New(themeui.Config{Router: r, Pick: func(c *gin.Context) themeui.Theme {
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		return theme
	}}).Init())

	projects := projectapi.New(projectapi.Config{
		Router: r, Auth: demoAuth{}, DB: db, Dialect: "sqlite",
		Manager: func(u authapi.User) bool { return u.ID == "demo" },
	})
	check(projects.Init())
	ctx := context.Background()
	p, err := projects.Create(ctx, projectapi.Project{Name: "Sok Website", Client: "Ann", Summary: "New storefront"})
	check(err)
	_, err = projects.SaveTask(ctx, projectapi.Task{Project: p.ID, Title: "Design home page", State: projectapi.Doing})
	check(err)

	r.GET("/", func(c *gin.Context) {
		if name, set := c.GetQuery("theme"); set {
			if theme, ok := themeui.Find(name); ok {
				c.SetCookie("theme", theme.Name, 0, "/", "", false, true)
			} else {
				c.SetCookie("theme", "", -1, "/", "", false, true)
			}
			c.Redirect(http.StatusSeeOther, "/")
			return
		}
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		c.Header("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(c.Writer, gin.H{"Themes": themeui.Themes, "Theme": theme, "Code": p.Code, "ID": p.ID}); err != nil {
			log.Print(err)
		}
	})
	check(r.Run("127.0.0.1:8125"))
}
