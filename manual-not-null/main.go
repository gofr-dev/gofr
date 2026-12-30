package main

import (
	"time"

	"gofr.dev/pkg/gofr"
)

type User struct {
	ID        int       `json:"id" form:"id"`
	Name      string    `json:"name" form:"name" sql:"not_null"`
	Active    bool      `json:"active" form:"active" sql:"not_null"`
	CreatedAt time.Time `json:"createdAt" form:"createdAt" sql:"not_null"`
}

func (*User) TableName() string { return "manual_users" }

func (*User) RestPath() string { return "users" }

func main() {
	app := gofr.New()

	if err := app.AddRESTHandlers(&User{}); err != nil {
		app.Logger().Fatal(err)
	}

	app.Run()
}
