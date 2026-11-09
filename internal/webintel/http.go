package webintel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
)

func NewHTTPHandler(service *Service, healthProviders []HealthProvider) http.Handler {
	mux := http.NewServeMux()
	RegisterRoutes(mux, service, healthProviders)
	return withJSONContentType(mux)
}

func RegisterRoutes(mux *http.ServeMux, service *Service, healthProviders []HealthProvider) {
	mux.HandleFunc("GET /healthz", func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/capabilities", func(response http.ResponseWriter, request *http.Request) {
		health := make([]ProviderHealth, 0, len(healthProviders))
		for _, provider := range healthProviders {
			health = append(health, provider.Health(request.Context()))
		}
		writeJSON(response, http.StatusOK, health)
	})
	mux.HandleFunc("POST /api/web/search", func(response http.ResponseWriter, request *http.Request) {
		var input SearchRequest
		if err := decodeJSON(request, &input); err != nil {
			writeError(response, http.StatusBadRequest, err)
			return
		}
		result, err := service.Search(request.Context(), input)
		if err != nil {
			if delay := RetryDelay(err); delay > 0 {
				response.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(delay.Seconds()))))
			}
			status := http.StatusInternalServerError
			if errors.Is(err, ErrUnavailable) || containsUnavailable(err) {
				status = http.StatusServiceUnavailable
			}
			writeError(response, status, err)
			return
		}
		writeJSON(response, http.StatusOK, result)
	})
	mux.HandleFunc("POST /api/web/fetch", func(response http.ResponseWriter, request *http.Request) {
		var input FetchRequest
		if err := decodeJSON(request, &input); err != nil {
			writeError(response, http.StatusBadRequest, err)
			return
		}
		result, err := service.Fetch(request.Context(), input)
		if err != nil {
			if delay := RetryDelay(err); delay > 0 {
				response.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(delay.Seconds()))))
			}
			status := http.StatusInternalServerError
			if errors.Is(err, ErrUnavailable) || containsUnavailable(err) {
				status = http.StatusServiceUnavailable
			}
			writeError(response, status, err)
			return
		}
		writeJSON(response, http.StatusOK, result)
	})
}

func decodeJSON(request *http.Request, destination any) error {
	const maxJSONBody = 64 << 10
	body, err := io.ReadAll(io.LimitReader(request.Body, maxJSONBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxJSONBody {
		return fmt.Errorf("request body exceeds %d bytes", maxJSONBody)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	return nil
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func writeError(response http.ResponseWriter, status int, err error) {
	writeJSON(response, status, map[string]string{"error": err.Error()})
}

func withJSONContentType(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(response, request)
	})
}

func containsUnavailable(err error) bool {
	return err != nil && strings.Contains(err.Error(), ErrUnavailable.Error())
}
