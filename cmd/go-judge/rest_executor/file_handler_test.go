package restexecutor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/criyle/go-judge/filestore"
)

func TestFilePost(t *testing.T) {
	// Create a temporary directory for the file store
	tempDir := t.TempDir()

	// Initialize the file store
	router := http.NewServeMux()
	f := &fileHandle{fs: filestore.NewFileLocalStore(tempDir)}
	router.HandleFunc("POST /file", f.filePost)

	// Create a buffer to simulate multipart form
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// Create a form file
	fileWriter, err := writer.CreateFormFile("file", "test.py")
	if err != nil {
		t.Fatalf("Failed to create form file: %v", err)
	}
	// Write some content to the file
	contentToWrite := "print(58 - 7 * 3)"
	_, err = fileWriter.Write([]byte(contentToWrite))
	if err != nil {
		t.Fatalf("Failed to write to form file: %v", err)
	}

	err = writer.Close()
	if err != nil {
		t.Fatalf("Failed to close writer: %v", err)
	}

	// Create HTTP request
	req := httptest.NewRequest("POST", "/file", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	// Record the response
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// Check the response status code
	if w.Code != http.StatusOK {
		t.Fatalf("Expected status %d, got %d", http.StatusOK, w.Code)
	}

	var fileID string
	if err := json.Unmarshal(w.Body.Bytes(), &fileID); err != nil || fileID == "" {
		t.Fatalf("invalid file ID: %q", w.Body.String())
	}

	// Check if the file is stored correctly
	filePath := filepath.Join(tempDir, fileID)
	_, err = os.Stat(filePath)
	if os.IsNotExist(err) {
		t.Fatalf("File should exist in the storage: %v", err)
	}
	// Read the file content
	file, err := os.Open(filePath)
	if err != nil {
		t.Fatalf("Failed to open file: %v", err)
	}
	defer file.Close()
	content := make([]byte, len(contentToWrite))
	_, err = file.Read(content)
	if err != nil {
		t.Fatalf("Failed to read file: %v", err)
	}
	// Check if the content matches
	if string(content) != contentToWrite {
		t.Fatalf("File content does not match: expected %s, got %s", contentToWrite, string(content))
	}
}

func uploadRequest(t *testing.T, store filestore.FileStore, contentType string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := http.NewServeMux()
	r.HandleFunc("POST /file", (&fileHandle{fs: store}).filePost)
	req := httptest.NewRequest(http.MethodPost, "/file", body)
	req.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

type uploadReaderFunc func([]byte) (int, error)

func (f uploadReaderFunc) Read(p []byte) (int, error) { return f(p) }

func TestFilePostStreamsFirstFile(t *testing.T) {
	dir := t.TempDir()
	store := filestore.NewFileLocalStore(dir)
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	if err := m.WriteField("file", "not a file"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFormFile("other", "other.bin"); err != nil {
		t.Fatal(err)
	}
	part, err := m.CreateFormFile("file", "file.bin")
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{0, 1, 2, 255}, 64<<10)
	if _, err := part.Write(payload); err != nil {
		t.Fatal(err)
	}
	split := body.Len()
	if _, err := m.CreateFormFile("file", "ignored.bin"); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	// Check during the request, before the first file's closing boundary arrives.
	checkProgress := uploadReaderFunc(func([]byte) (int, error) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected one in-progress upload, got %v, %v", entries, err)
		}
		if info, err := entries[0].Info(); err != nil || info.Size() == 0 {
			t.Fatalf("no data written before the end of the upload: %v", err)
		}
		return 0, io.EOF
	})
	b := body.Bytes()
	reader := io.MultiReader(bytes.NewReader(b[:split]), checkProgress, bytes.NewReader(b[split:]))
	w := uploadRequest(t, store, m.FormDataContentType(), reader)
	var id string
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &id) != nil {
		t.Fatalf("unexpected response: %d %s", w.Code, w.Body)
	}
	if files := store.List(); len(files) != 1 || files[id] != "file.bin" {
		t.Fatalf("unexpected files: %v", files)
	}
	got, err := os.ReadFile(filepath.Join(dir, id))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("unexpected upload: %d bytes, %v", len(got), err)
	}
}

type failingAddStore struct{ filestore.FileStore }

func (failingAddStore) Add(string, string) (string, error) {
	return "", errors.New("store error")
}

func TestFilePostFormHandling(t *testing.T) {
	const header = "--boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"test.txt\"\r\n\r\n"
	const end = "\r\n--boundary--\r\n"
	const field = "--boundary\r\nContent-Disposition: form-data; name=\"other\"\r\n\r\nvalue\r\n"
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"empty file", header + end, 200},
		{"missing file", field + "--boundary--\r\n", 400},
		{"truncated file", header + "partial", 400},
		{"invalid trailing part", header + "data\r\n--boundary\r\ninvalid header\r\n\r\n" + end, 400},
		{"too many parts", strings.Repeat(field, 1000) + header + end, 400},
		{"store error", header + "data" + end, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := filestore.NewFileLocalStore(t.TempDir())
			if tc.want == 500 {
				store = failingAddStore{store}
			}
			w := uploadRequest(t, store, "multipart/form-data; boundary=boundary", strings.NewReader(tc.body))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
			if tc.want != 200 && len(store.List()) != 0 {
				t.Fatal("incomplete upload left in store")
			}
		})
	}
}

// CreateFileWithContent creates a file with the specified content in the given directory
func CreateFileWithContent(filePath, content string) error {
	// Create a file with the specified content
	return os.WriteFile(filePath, []byte(content), 0644)
}

// TestFileGet tests the file retrieval functionality
func TestFileGet(t *testing.T) {
	// Create a temporary directory for the file store
	tempDir := t.TempDir()

	// Initialize the file store
	router := http.NewServeMux()
	f := &fileHandle{fs: filestore.NewFileLocalStore(tempDir)}
	router.HandleFunc("GET /file", f.fileGet)

	type FileToCreate struct {
		Name    string
		Content string
	}

	filesToCreate := []FileToCreate{
		{"test1.py", "print(58 - 7 * 3)"},
		{"test2.py", "print(58 + 7 * 3)"},
		{"test3.py", "print(58 / 7 * 3)"},
	}

	// Create files in the temporary directory
	for _, file := range filesToCreate {
		filePath := filepath.Join(tempDir, file.Name)
		err := CreateFileWithContent(filePath, file.Content)
		if err != nil {
			t.Fatalf("Failed to create file: %v", err)
		}
	}

	// Create HTTP request
	req := httptest.NewRequest("GET", "/file", nil)

	// Record the response
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// Check the response status code
	if w.Code != http.StatusOK {
		t.Fatalf("Expected status %d, got %d", http.StatusOK, w.Code)
	}

	fileIDs := w.Body.String()
	t.Logf("File IDs: %s", fileIDs)
	for _, file := range filesToCreate {
		testFileName := file.Name
		// Check if the file ID is present in the response
		if !strings.Contains(fileIDs, testFileName) {
			t.Fatalf("Expected file ID %s to be present in the response", testFileName)
		}
	}
}

// TestFileIDGet tests the file retrieval by ID functionality
func TestFileIDGet(t *testing.T) {
	// Create a temporary directory for the file store
	tempDir := t.TempDir()

	// Initialize the file store
	router := http.NewServeMux()
	f := &fileHandle{fs: filestore.NewFileLocalStore(tempDir)}
	router.HandleFunc("GET /file/{fid}", f.fileIDGet)

	// Create a test file
	testFileName := "test.py"
	testFilePath := filepath.Join(tempDir, testFileName)
	err := CreateFileWithContent(testFilePath, "print(58 - 7 * 3)")
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// Add the file to the file store
	fileID, err := f.fs.Add(testFileName, testFilePath)
	if err != nil {
		t.Fatalf("Failed to add file to storage: %v", err)
	}

	// Create HTTP request
	req := httptest.NewRequest("GET", "/file/"+fileID, nil)

	// Record the response
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// Check the response status code
	if w.Code != http.StatusOK {
		t.Fatalf("Expected status %d, got %d", http.StatusOK, w.Code)
	}

	bodyString := w.Body.String()

	expectedContent := "print(58 - 7 * 3)"
	if bodyString != expectedContent {
		t.Fatalf("Expected response body %s, got %s", expectedContent, bodyString)
	}
}

// TestFileIDDelete tests the file deletion functionality
func TestFileIDDelete(t *testing.T) {
	// Create a temporary directory for the file store
	tempDir := t.TempDir()

	// Initialize the file store
	router := http.NewServeMux()
	f := &fileHandle{fs: filestore.NewFileLocalStore(tempDir)}
	router.HandleFunc("DELETE /file/{fid}", f.fileIDDelete)

	// Create a test file
	testFileName := "test.py"
	testFilePath := filepath.Join(tempDir, testFileName)
	err := CreateFileWithContent(testFilePath, "print(58 - 7 * 3)")
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// Add the file to the file store
	fileID, err := f.fs.Add(testFileName, testFilePath)
	if err != nil {
		t.Fatalf("Failed to add file to storage: %v", err)
	}

	// Create HTTP request
	req := httptest.NewRequest("DELETE", "/file/"+fileID, nil)

	// Record the response
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// Check the response status code
	if w.Code != http.StatusOK {
		t.Fatalf("Expected status %d, got %d", http.StatusOK, w.Code)
	}

	// Check if the file is deleted from the storage
	if _, err := os.Stat(filepath.Join(tempDir, fileID)); !os.IsNotExist(err) {
		t.Fatalf("Expected file to be deleted, but it still exists")
	}
}
