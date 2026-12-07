package user

import "fmt"

type User struct {
	Name  string
	Email string
}

// Greeting returns a personalized greeting.
func (u *User) Greeting() string {
	return fmt.Sprintf("Hello, %s!", u.Name)
}

// FindUser looks up a user by name. Returns nil if not found.
func FindUser(name string) *User {
	users := map[string]*User{
		"alice": {Name: "Alice", Email: "alice@example.com"},
		"bob":   {Name: "Bob", Email: "bob@example.com"},
	}
	return users[name]
}

// WelcomeUser returns a greeting for the given username.
func WelcomeUser(name string) string {
	u := FindUser(name)
	if u == nil {
		return "Hello, stranger!"
	}
	return u.Greeting()
}
