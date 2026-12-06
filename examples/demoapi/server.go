// Package demoapi implements the rooms and products acceptance fixtures.
package demoapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

type room struct {
	ID     string `json:"id"`
	Number string `json:"number"`
}

type product struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Price int    `json:"price"`
}

type api struct {
	defective bool
	mu        sync.Mutex
	next      int
	products  map[string]product
}

// New returns a fresh fixture with one room (101) and an empty catalog.
// The defective version leaks room 101 on misses and writes rejected prices.
func New(defective bool) http.Handler {
	a := &api{defective: defective, products: make(map[string]product)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rooms/{$}", a.listRooms)
	mux.HandleFunc("GET /rooms/{id}", a.getRoom)
	mux.HandleFunc("POST /products", a.createProduct)
	mux.HandleFunc("GET /products/{id}", a.getProduct)
	mux.HandleFunc("PATCH /products/{id}/price", a.updateProductPrice)
	return mux
}

func (a *api) listRooms(w http.ResponseWriter, r *http.Request) {
	rooms := []room{}
	number, filtered := r.URL.Query()["number"]
	if !filtered || number[0] == "101" || (a.defective && number[0] != "") {
		rooms = append(rooms, room{ID: "101", Number: "101"})
	}
	writeJSON(w, http.StatusOK, rooms)
}

func (a *api) getRoom(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != "101" && !a.defective {
		writeError(w, http.StatusNotFound, "room not found")
		return
	}
	writeJSON(w, http.StatusOK, room{ID: "101", Number: "101"})
}

func (a *api) createProduct(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name  string `json:"name"`
		Price *int   `json:"price"`
	}
	if !decodeBody(w, r, &input) || strings.TrimSpace(input.Name) == "" || input.Price == nil || *input.Price < 0 {
		writeError(w, http.StatusBadRequest, "a name and non-negative price are required")
		return
	}
	a.mu.Lock()
	a.next++
	value := product{ID: strconv.Itoa(a.next), Name: input.Name, Price: *input.Price}
	a.products[value.ID] = value
	a.mu.Unlock()
	w.Header().Set("Location", "/products/"+value.ID)
	writeJSON(w, http.StatusCreated, value)
}

func (a *api) getProduct(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	value, exists := a.products[r.PathValue("id")]
	a.mu.Unlock()
	if !exists {
		writeError(w, http.StatusNotFound, "product not found")
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func (a *api) updateProductPrice(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Price *int `json:"price"`
	}
	if !decodeBody(w, r, &input) || input.Price == nil {
		writeError(w, http.StatusBadRequest, "a price is required")
		return
	}
	id, price := r.PathValue("id"), *input.Price
	a.mu.Lock()
	value, exists := a.products[id]
	if exists && (price >= 0 || a.defective) {
		value.Price = price
		a.products[id] = value
	}
	a.mu.Unlock()
	switch {
	case !exists:
		writeError(w, http.StatusNotFound, "product not found")
	case price < 0:
		writeError(w, http.StatusUnprocessableEntity, "price must be non-negative")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst) == nil && decoder.Decode(new(any)) == io.EOF
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
