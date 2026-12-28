package restexecutor

import (
	"encoding/json"
	"net/http"
)

// Register registers the executor's routes.
type Register interface {
	Register(*http.ServeMux)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
