package alist

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExistsTreatsOpenListObjectNotFoundAsMissing(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		wantExists bool
		wantErr    bool
	}{
		{
			name:       "openlist 500 object not found",
			statusCode: http.StatusOK,
			body:       `{"code":500,"message":"failed to get obj: object not found","data":null}`,
			wantExists: false,
		},
		{
			name:       "alist 404",
			statusCode: http.StatusOK,
			body:       `{"code":404,"message":"object not found","data":null}`,
			wantExists: false,
		},
		{
			name:       "openlist 500 no such file",
			statusCode: http.StatusOK,
			body:       `{"code":500,"message":"failed to get obj: no such file or directory","data":null}`,
			wantExists: false,
		},
		{
			name:       "other 500 is still an error",
			statusCode: http.StatusOK,
			body:       `{"code":500,"message":"failed to get obj: internal error","data":null}`,
			wantErr:    true,
		},
		{
			name:       "401 with not found text is still an error",
			statusCode: http.StatusOK,
			body:       `{"code":401,"message":"object not found","data":null}`,
			wantErr:    true,
		},
		{
			name:       "403 with not found text is still an error",
			statusCode: http.StatusOK,
			body:       `{"code":403,"message":"object not found","data":null}`,
			wantErr:    true,
		},
		{
			name:       "exists",
			statusCode: http.StatusOK,
			body:       `{"code":200,"message":"success","data":{"name":"a.txt","size":1,"is_dir":false}}`,
			wantExists: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/fs/get" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(server.Close)

			storage := &Alist{baseURL: server.URL, client: server.Client()}
			exists, err := storage.Exists(t.Context(), "a.txt")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Exists() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Exists() error = %v", err)
			}
			if exists != tt.wantExists {
				t.Fatalf("Exists() = %v, want %v", exists, tt.wantExists)
			}
		})
	}
}
