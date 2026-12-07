package handler

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
)

// UserHandler groups the user endpoints.
type UserHandler struct {
	logger *log.Logger
}

// NewUserHandler returns a UserHandler that logs through logger.
func NewUserHandler(logger *log.Logger) *UserHandler {
	return &UserHandler{logger: logger}
}

// HandleUser processes user-related HTTP requests.
func HandleUser(w http.ResponseWriter, r *http.Request) {
	NewUserHandler(log.Default()).ServeHTTP(w, r)
}

// ServeHTTP logs the request and dispatches it.
func (h *UserHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.logger.Printf("%s %s", r.Method, r.URL.Path)
	switch r.Method {
	case "GET":
		h.get(w, r)
	case "POST":
		h.post(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *UserHandler) get(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return
	}
	resp := map[string]string{"greeting": fmt.Sprintf("Hello, %s!", name)}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (h *UserHandler) post(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if body.Name == "" || body.Email == "" {
		http.Error(w, "name and email required", http.StatusBadRequest)
		return
	}
	if !h.validate(body.Email) {
		http.Error(w, "invalid email", http.StatusBadRequest)
		return
	}
	resp := map[string]string{"status": "created", "name": body.Name}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (h *UserHandler) validate(email string) bool {
	return strings.Contains(email, "@")
}
