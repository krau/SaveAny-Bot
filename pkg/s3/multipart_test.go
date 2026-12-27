package s3

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// putMultipartWithCompletion uploads a small object to a fake server that
// answers CompleteMultipartUpload with 200 OK and the given body.
func putMultipartWithCompletion(t *testing.T, body string) (aborted bool, err error) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read request body: %v", err)
		}
		query := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && query.Has("uploads"):
			io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && query.Has("partNumber"):
			w.Header().Set("ETag", `"etag-1"`)
		case r.Method == http.MethodPost && query.Get("uploadId") == "upload-1":
			io.WriteString(w, body)
		case r.Method == http.MethodDelete && query.Get("uploadId") == "upload-1":
			aborted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	client, err := NewClient(&Config{
		Endpoint:        srv.URL,
		Region:          "us-east-1",
		BucketName:      "bucket",
		AccessKeyID:     "key",
		SecretAccessKey: "secret",
		PathStyle:       true,
		HttpClient:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	content := []byte("content")
	err = client.putMultipart(t.Context(), "video.mp4", bytes.NewReader(content), int64(len(content)), true)
	return aborted, err
}

func TestMultipartCompleteErrorInOKResponse(t *testing.T) {
	// S3 may pad the body with whitespace to keep the connection open.
	body := `<?xml version="1.0" encoding="UTF-8"?>` + strings.Repeat("\n ", 4096) +
		`<Error><Code>InternalError</Code><Message>We encountered an internal error. Please try again.</Message></Error>`

	aborted, err := putMultipartWithCompletion(t, body)
	if err == nil {
		t.Fatal("putMultipart reported success although S3 did not create the object")
	}
	if !strings.Contains(err.Error(), "InternalError") {
		t.Errorf("error %q does not include the S3 error code", err)
	}
	if !aborted {
		t.Error("failed multipart upload was not aborted")
	}
}

func TestMultipartCompleteSuccessResponse(t *testing.T) {
	cases := map[string]string{
		"result": `<?xml version="1.0" encoding="UTF-8"?>
<CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Key>video.mp4</Key><ETag>"etag"</ETag></CompleteMultipartUploadResult>`,
		"leading whitespace": " \n \n" + `<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult><Key>video.mp4</Key></CompleteMultipartUploadResult>`,
		"empty body":         "",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			aborted, err := putMultipartWithCompletion(t, body)
			if err != nil {
				t.Fatalf("putMultipart failed: %v", err)
			}
			if aborted {
				t.Error("completed multipart upload was aborted")
			}
		})
	}
}
