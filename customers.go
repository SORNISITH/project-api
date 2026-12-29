package projectapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	dbtable "github.com/SORNISITH/db-table"
)

// Customer [Public]: somebody we work for; no account, only the link of a project.
type Customer struct {
	ID        string `json:"id" db:"id,key,size=40"`
	Name      string `json:"name" db:"name,size=100"`
	Company   string `json:"company" db:"company,size=100"`
	Email     string `json:"email" db:"email,size=254,index"`
	Phone     string `json:"phone" db:"phone,size=40"`
	Note      string `json:"note" db:"note"`
	CreatedAt int64  `json:"created_at" db:"created_at,index"`
	Projects  int    `json:"projects" db:"-"` // all projects of this customer
	Open      int    `json:"open" db:"-"`     // those that are not closed
}

// Customers [Public]: returns 1000 customers at most, with the number of their projects.
func (m *Module) Customers(ctx context.Context) ([]Customer, error) {
	all, err := m.customers.Find(ctx, "ORDER BY name, id LIMIT 1000")
	if err != nil {
		return nil, err
	}
	rows, err := m.config.DB.QueryContext(ctx, "SELECT customer, COUNT(*), SUM(CASE WHEN closed THEN 0 ELSE 1 END) FROM "+m.projects.Name+" WHERE customer <> '' GROUP BY customer")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	count := map[string][2]int{}
	for rows.Next() {
		var id string
		var n [2]int
		if err := rows.Scan(&id, &n[0], &n[1]); err != nil {
			return nil, err
		}
		count[id] = n
	}
	for i, c := range all {
		all[i].Projects, all[i].Open = count[c.ID][0], count[c.ID][1]
	}
	return all, rows.Err()
}

// SaveCustomer [Public]: adds a customer, or changes the one with this ID, also in the projects.
func (m *Module) SaveCustomer(ctx context.Context, c Customer) (Customer, error) {
	if err := errors.Join(clean("name", &c.Name, 100, true), clean("company", &c.Company, 100, false), clean("email", &c.Email, 254, false), clean("phone", &c.Phone, 40, false), clean("note", &c.Note, 5000, false)); err != nil {
		return c, err
	}
	if c.ID == "" {
		c.ID, c.CreatedAt = newID(), time.Now().UnixMilli()
		return c, m.customers.Insert(ctx, c)
	}
	old, err := one(m.customers.Find(ctx, "WHERE id = ?", c.ID))
	if err != nil {
		return c, err
	}
	c.CreatedAt = old.CreatedAt
	return c, dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		_, a := m.customers.In(tx).Exec(ctx, "UPDATE {t} SET name = ?, company = ?, email = ?, phone = ?, note = ? WHERE id = ?", c.Name, c.Company, c.Email, c.Phone, c.Note, c.ID)
		_, b := m.projects.In(tx).Exec(ctx, "UPDATE {t} SET client = ?, email = ? WHERE customer = ?", c.Name, c.Email, c.ID)
		return errors.Join(a, b)
	})
}

// DeleteCustomer [Public]: removes a customer without open projects; the closed ones keep the name, their links stop.
func (m *Module) DeleteCustomer(ctx context.Context, id string) error {
	return dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		projects := m.projects.In(tx)
		open, err := projects.Find(ctx, "WHERE customer = ? AND closed = FALSE LIMIT 500", id)
		if err != nil {
			return err
		}
		if len(open) > 0 {
			return &Error{http.StatusConflict, fmt.Sprintf("this customer has %d open projects: close them or give them another customer first", len(open))}
		}
		if _, err := projects.Exec(ctx, "UPDATE {t} SET customer = '', email = '', link_off = TRUE, updated_at = updated_at + 1 WHERE customer = ?", id); err != nil {
			return err
		}
		n, err := m.customers.In(tx).Exec(ctx, "DELETE FROM {t} WHERE id = ?", id)
		if err == nil && n == 0 {
			err = ErrNotFound
		}
		return err
	})
}

// useCustomer [Private]: writes the name and email of the customer into the project.
func (m *Module) useCustomer(ctx context.Context, p *Project) error {
	if p.Customer == "" {
		return nil
	}
	c, err := one(m.customers.Find(ctx, "WHERE id = ?", p.Customer))
	if errors.Is(err, ErrNotFound) {
		return bad("unknown customer")
	}
	p.Client, p.Email = c.Name, c.Email
	return err
}

// newCustomer [Private]: finds or adds the customer of a new project that has only a name and an email.
func (m *Module) newCustomer(ctx context.Context, p *Project) error {
	if p.Client == "" {
		return nil
	}
	where, values := "WHERE email = '' AND name = ?", p.Client
	if p.Email != "" {
		where, values = "WHERE email = ?", p.Email
	}
	c, err := one(m.customers.Find(ctx, where+" ORDER BY created_at LIMIT 1", values))
	if errors.Is(err, ErrNotFound) {
		c, err = m.SaveCustomer(ctx, Customer{Name: p.Client, Email: p.Email})
	}
	p.Customer = c.ID
	return err
}

// active [Private]: tells if the link of the customer opens the project now.
func (p Project) active() bool {
	return !p.LinkOff && (p.LinkUntil == 0 || time.Now().UnixMilli() < p.LinkUntil)
}

// NewLink [Public]: makes a new secret link that works until a time, time.Time{} = no end; the old one stops working.
func (m *Module) NewLink(ctx context.Context, id string, until time.Time) (string, error) {
	end := int64(0)
	if !until.IsZero() {
		if end = until.UnixMilli(); end <= time.Now().UnixMilli() {
			return "", bad("the end of the link is in the past")
		}
	}
	code := newID()
	hash, sealed := m.seal(id, code)
	n, err := m.projects.Exec(ctx, "UPDATE {t} SET code = ?, sealed = ?, link_until = ?, link_off = FALSE, updated_at = updated_at + 1 WHERE id = ?", hash, sealed, end, id)
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return code, err
}

// StopLink [Public]: the link of the customer stops working at once.
func (m *Module) StopLink(ctx context.Context, id string) error {
	n, err := m.projects.Exec(ctx, "UPDATE {t} SET link_off = TRUE, updated_at = updated_at + 1 WHERE id = ?", id)
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return err
}

// Delete [Public]: removes a closed project with its tasks, approvals and messages.
func (m *Module) Delete(ctx context.Context, id string) error {
	return dbtable.Tx(ctx, m.config.DB, func(tx *sql.Tx) error {
		n, err := m.projects.In(tx).Exec(ctx, "DELETE FROM {t} WHERE id = ? AND closed = TRUE", id)
		if err != nil {
			return err
		}
		if n == 0 {
			return &Error{http.StatusConflict, "close the project first"}
		}
		_, a := m.members.In(tx).Exec(ctx, "DELETE FROM {t} WHERE project = ?", id)
		_, b := m.tasks.In(tx).Exec(ctx, "DELETE FROM {t} WHERE project = ?", id)
		_, c := m.approvals.In(tx).Exec(ctx, "DELETE FROM {t} WHERE project = ?", id)
		_, d := m.messages.In(tx).Exec(ctx, "DELETE FROM {t} WHERE project = ?", id)
		_, e := m.logs.In(tx).Exec(ctx, "DELETE FROM {t} WHERE project = ?", id)
		return errors.Join(a, b, c, d, e)
	})
}
