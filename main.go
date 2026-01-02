package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/joho/godotenv"

	_ "github.com/jackc/pgx/v5/stdlib"
)

/****************** Models ******************/

type Product struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Price       int    `json:"price"`    // integer (e.g., INR minor units)
	Currency    string `json:"currency"` // default INR
	Stock       int    `json:"stock"`
	Category    string `json:"category"` // default general
}

/****************** Utils ******************/

func genID(prefix string) string { return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func errorJSON(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

/****************** Store (PostgreSQL) ******************/

type ProductStore struct{ DB *sql.DB }

func NewProductStore(db *sql.DB) *ProductStore { return &ProductStore{DB: db} }

// List with optional filters
func (s *ProductStore) List(ctx context.Context, category, q string, minPrice, maxPrice *int) ([]Product, error) {
	query := `
SELECT id, name, description, price, currency, stock, category
FROM public.products
WHERE 1=1`
	args := []any{}
	clauses := []string{}

	if category != "" {
		clauses = append(clauses, fmt.Sprintf("AND LOWER(category)=LOWER($%d)", len(args)+1))
		args = append(args, category)
	}
	if q != "" {
		like := "%" + strings.ToLower(q) + "%"
		clauses = append(clauses, fmt.Sprintf("AND (LOWER(name) LIKE $%d OR LOWER(description) LIKE $%d)", len(args)+1, len(args)+2))
		args = append(args, like, like)
	}
	if minPrice != nil {
		clauses = append(clauses, fmt.Sprintf("AND price >= $%d", len(args)+1))
		args = append(args, *minPrice)
	}
	if maxPrice != nil {
		clauses = append(clauses, fmt.Sprintf("AND price <= $%d", len(args)+1))
		args = append(args, *maxPrice)
	}

	query += " " + strings.Join(clauses, " ") + " ORDER BY name ASC"

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Product
	for rows.Next() {
		var p Product
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Price, &p.Currency, &p.Stock, &p.Category); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *ProductStore) GetByID(ctx context.Context, id string) (*Product, error) {
	row := s.DB.QueryRowContext(ctx, `
SELECT id, name, description, price, currency, stock, category
FROM public.products WHERE id=$1`, id)

	var p Product
	if err := row.Scan(&p.ID, &p.Name, &p.Description, &p.Price, &p.Currency, &p.Stock, &p.Category); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

func (s *ProductStore) Create(ctx context.Context, p *Product) error {
	if p.ID == "" {
		p.ID = genID("p")
	}
	if p.Currency == "" {
		p.Currency = "INR"
	}
	if p.Category == "" {
		p.Category = "general"
	}
	_, err := s.DB.ExecContext(ctx, `
INSERT INTO public.products (id, name, description, price, currency, stock, category, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7, now(), now())`,
		p.ID, p.Name, p.Description, p.Price, p.Currency, p.Stock, p.Category)
	return err
}

func (s *ProductStore) Put(ctx context.Context, id string, p *Product) (*Product, error) {
	res, err := s.DB.ExecContext(ctx, `
UPDATE public.products
SET name=$1, description=$2, price=$3, currency=$4, stock=$5, category=$6, updated_at=now()
WHERE id=$7`,
		p.Name, p.Description, p.Price, p.Currency, p.Stock, p.Category, id)
	if err != nil {
		return nil, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return nil, nil
	}
	return s.GetByID(ctx, id)
}

func (s *ProductStore) Patch(ctx context.Context, id string, patch map[string]any) (*Product, error) {
	cur, err := s.GetByID(ctx, id)
	if err != nil || cur == nil {
		return nil, err
	}
	if v, ok := patch["name"].(string); ok {
		cur.Name = v
	}
	if v, ok := patch["description"].(string); ok {
		cur.Description = v
	}
	if v, ok := patch["price"].(float64); ok {
		cur.Price = int(v)
	}
	if v, ok := patch["currency"].(string); ok {
		cur.Currency = v
	}
	if v, ok := patch["stock"].(float64); ok {
		cur.Stock = int(v)
	}
	if v, ok := patch["category"].(string); ok {
		cur.Category = v
	}
	return s.Put(ctx, id, cur)
}

func (s *ProductStore) Delete(ctx context.Context, id string) (*Product, error) {
	p, err := s.GetByID(ctx, id)
	if err != nil || p == nil {
		return nil, err
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM public.products WHERE id=$1`, id); err != nil {
		return nil, err
	}
	return p, nil
}

/****************** Handlers ******************/

type Server struct {
	DB    *sql.DB
	Store *ProductStore
}

// GET /api/products
func (s *Server) ListProducts(w http.ResponseWriter, r *http.Request) {
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	var minP, maxP *int
	if ms := r.URL.Query().Get("minPrice"); ms != "" {
		if v, err := strconv.Atoi(ms); err == nil {
			minP = &v
		}
	}
	if xs := r.URL.Query().Get("maxPrice"); xs != "" {
		if v, err := strconv.Atoi(xs); err == nil {
			maxP = &v
		}
	}

	items, err := s.Store.List(r.Context(), category, q, minP, maxP)
	if err != nil {
		errorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(items), "items": items})
}

// GET /api/products/{id}
func (s *Server) GetProduct(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	p, err := s.Store.GetByID(r.Context(), id)
	if err != nil {
		errorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	if p == nil {
		errorJSON(w, http.StatusNotFound, "Product not found")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// POST /api/products
func (s *Server) CreateProduct(w http.ResponseWriter, r *http.Request) {
	var body Product
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		errorJSON(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	if body.Name == "" || body.Price == 0 {
		errorJSON(w, http.StatusBadRequest, "name and numeric price are required")
		return
	}
	if body.Currency == "" {
		body.Currency = "INR"
	}
	if body.Category == "" {
		body.Category = "general"
	}
	if body.ID == "" {
		body.ID = genID("p")
	}

	if err := s.Store.Create(r.Context(), &body); err != nil {
		errorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, body)
}

// PUT /api/products/{id}
func (s *Server) PutProduct(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body Product
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		errorJSON(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	if body.Name == "" || body.Price == 0 || body.Currency == "" {
		errorJSON(w, http.StatusBadRequest, "name, numeric price, currency are required for PUT")
		return
	}
	p, err := s.Store.Put(r.Context(), id, &body)
	if err != nil {
		errorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	if p == nil {
		errorJSON(w, http.StatusNotFound, "Product not found")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// PATCH /api/products/{id}
func (s *Server) PatchProduct(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		errorJSON(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	p, err := s.Store.Patch(r.Context(), id, patch)
	if err != nil {
		errorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	if p == nil {
		errorJSON(w, http.StatusNotFound, "Product not found")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// DELETE /api/products/{id}
func (s *Server) DeleteProduct(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	p, err := s.Store.Delete(r.Context(), id)
	if err != nil {
		errorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	if p == nil {
		errorJSON(w, http.StatusNotFound, "Product not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": p})
}

/****************** Main ******************/

func main() {
	_ = godotenv.Load()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		panic("DATABASE_URL not set (create .env with DATABASE_URL)")
	}

	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		panic(err)
	}
	if err := db.Ping(); err != nil {
		panic(err)
	}

	s := &Server{
		DB:    db,
		Store: NewProductStore(db),
	}

	r := chi.NewRouter()
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type"},
		MaxAge:         300,
	}))

	// Root
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name":    "Products API (Go + PostgreSQL) — no images",
			"version": "1.0.0",
			"endpoints": []string{
				"GET    /api/products",
				"GET    /api/products/{id}",
				"POST   /api/products",
				"PUT    /api/products/{id}",
				"PATCH  /api/products/{id}",
				"DELETE /api/products/{id}",
			},
		})
	})

	// Products routes
	r.Route("/api/products", func(r chi.Router) {
		r.Get("/", s.ListProducts)
		r.Post("/", s.CreateProduct)
		r.Route("/{id}", func(r chi.Router) {
			r.Get("/", s.GetProduct)
			r.Put("/", s.PutProduct)
			r.Patch("/", s.PatchProduct)
			r.Delete("/", s.DeleteProduct)
		})
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
	}
	fmt.Printf("Products API running on http://localhost:%s \n", port)
	if err := http.ListenAndServe(":"+port, r); err != nil {
		panic(err)
	}
}
