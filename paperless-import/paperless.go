package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type PaperlessNamedObject struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type PaperlessNamedObjectPage struct {
	Results []PaperlessNamedObject `json:"results"`
}

type PaperlessSelectOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type PaperlessCustomField struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	DataType  string `json:"data_type"`
	ExtraData struct {
		SelectOptions []PaperlessSelectOption `json:"select_options"`
	} `json:"extra_data"`
}

func (p *Paperless) customFieldDefinitions(ctx context.Context) (map[string]PaperlessCustomField, error) {
	data, err := p.request(ctx, http.MethodGet, "custom_fields/?page_size=1000", "", nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Results []PaperlessCustomField `json:"results"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		var fields []PaperlessCustomField
		if err2 := json.Unmarshal(data, &fields); err2 != nil {
			return nil, err
		}
		page.Results = fields
	}
	definitions := make(map[string]PaperlessCustomField, len(page.Results))
	for _, field := range page.Results {
		definitions[field.Name] = field
	}
	return definitions, nil
}

type Task struct {
	TaskID             string         `json:"task_id"`
	Status             string         `json:"status"`
	ResultData         map[string]any `json:"result_data"`
	RelatedDocumentIDs []int64        `json:"related_document_ids"`
	RelatedDocument    int64          `json:"related_document"`
	Result             string         `json:"result"`
}

type TaskPage struct {
	Results []Task `json:"results"`
}

type DuplicateDocument struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type PaperlessDocument struct {
	ID                 int64               `json:"id"`
	Tags               []int64             `json:"tags"`
	DuplicateDocuments []DuplicateDocument `json:"duplicate_documents"`
}

type Paperless struct {
	baseURL string
	version string
	token   string
	client  *http.Client
}

type PaperlessHTTPError struct {
	StatusCode int
	Status     string
	Body       string
}

func (e *PaperlessHTTPError) Error() string {
	return fmt.Sprintf("Paperless returned %s: %s", e.Status, e.Body)
}

func newPaperless(c Config) *Paperless {
	return &Paperless{
		baseURL: strings.TrimRight(c.Paperless.URL, "/") + "/api/",
		version: c.Paperless.APIVersion,
		token:   c.Paperless.Token,
		client:  &http.Client{Timeout: time.Duration(c.Runtime.HTTPTimeoutSeconds) * time.Second},
	}
}

func (p *Paperless) request(ctx context.Context, method, endpoint, contentType string, body io.Reader) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+strings.TrimLeft(endpoint, "/"), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Token "+p.token)
	req.Header.Set("Accept", "application/json; version="+p.version)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &PaperlessHTTPError{StatusCode: resp.StatusCode, Status: resp.Status, Body: strings.TrimSpace(string(data))}
	}
	return data, nil
}

func (p *Paperless) namedObjects(ctx context.Context, endpoint string) (map[string]int64, error) {
	found := make(map[string]int64)
	data, err := p.request(ctx, http.MethodGet, endpoint+"?page_size=1000", "", nil)
	if err != nil {
		return nil, err
	}
	var page PaperlessNamedObjectPage
	if err := json.Unmarshal(data, &page); err != nil {
		var objects []PaperlessNamedObject
		if err2 := json.Unmarshal(data, &objects); err2 != nil {
			return nil, err
		}
		page.Results = objects
	}
	for _, object := range page.Results {
		found[object.Name] = object.ID
	}
	return found, nil
}

func (p *Paperless) createNamedObject(ctx context.Context, endpoint, name string) (int64, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return 0, err
	}
	data, err := p.request(ctx, http.MethodPost, endpoint, "application/json", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	var object PaperlessNamedObject
	if err := json.Unmarshal(data, &object); err != nil {
		return 0, err
	}
	if object.ID == 0 {
		return 0, fmt.Errorf("Paperless created %q without returning an ID", name)
	}
	return object.ID, nil
}

func (p *Paperless) upload(ctx context.Context, path, title string, tagIDs []int64, correspondentID, documentTypeID int64, customFields map[string]any) (string, error) {
	customFieldsJSON, err := json.Marshal(customFields)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	bodyFile, err := os.CreateTemp("", "paperless-import-upload-*.multipart")
	if err != nil {
		return "", err
	}
	defer func() {
		_ = bodyFile.Close()
		_ = os.Remove(bodyFile.Name())
	}()
	mw := multipart.NewWriter(bodyFile)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{
		"name": "document", "filename": filepath.Base(path),
	}))
	header.Set("Content-Type", "application/pdf")
	part, err := mw.CreatePart(header)
	if err == nil {
		_, err = io.Copy(part, file)
	}
	if err == nil {
		err = mw.WriteField("title", title)
	}
	if err == nil && correspondentID != 0 {
		err = mw.WriteField("correspondent", strconv.FormatInt(correspondentID, 10))
	}
	if err == nil && documentTypeID != 0 {
		err = mw.WriteField("document_type", strconv.FormatInt(documentTypeID, 10))
	}
	for _, id := range tagIDs {
		if err != nil {
			break
		}
		err = mw.WriteField("tags", strconv.FormatInt(id, 10))
	}
	if err == nil && len(customFields) > 0 {
		err = mw.WriteField("custom_fields", string(customFieldsJSON))
	}
	if closeErr := mw.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("write upload body: %w", err)
	}
	bodyInfo, err := bodyFile.Stat()
	if err != nil {
		return "", err
	}
	if _, err := bodyFile.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	endpoint := p.baseURL + "documents/post_document/"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bodyFile)
	if err != nil {
		return "", err
	}
	req.ContentLength = bodyInfo.Size()
	req.Header.Set("Authorization", "Token "+p.token)
	req.Header.Set("Accept", "application/json; version="+p.version)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, reqErr := p.client.Do(req)
	if reqErr != nil {
		return "", reqErr
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return "", readErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &PaperlessHTTPError{StatusCode: resp.StatusCode, Status: resp.Status, Body: strings.TrimSpace(string(body))}
	}
	var taskID string
	if err := json.Unmarshal(body, &taskID); err != nil {
		var response map[string]any
		if err2 := json.Unmarshal(body, &response); err2 == nil {
			if value, ok := response["task_id"].(string); ok {
				taskID = value
			}
			if taskID == "" {
				if value, ok := response["id"].(string); ok {
					taskID = value
				}
			}
		}
		if taskID == "" {
			taskID = strings.Trim(strings.TrimSpace(string(body)), `"`)
		}
	}
	if taskID == "" {
		return "", errors.New("Paperless accepted the upload but returned no task UUID")
	}
	return taskID, nil
}

func (p *Paperless) task(ctx context.Context, id string) (*Task, error) {
	data, err := p.request(ctx, http.MethodGet, "tasks/?task_id="+url.QueryEscape(id), "", nil)
	if err != nil {
		return nil, err
	}
	var list []Task
	if err := json.Unmarshal(data, &list); err != nil {
		var page TaskPage
		if err2 := json.Unmarshal(data, &page); err2 == nil {
			list = page.Results
		} else {
			var task Task
			if err3 := json.Unmarshal(data, &task); err3 == nil && task.TaskID != "" {
				list = []Task{task}
			}
		}
	}
	for i := range list {
		if list[i].TaskID == id {
			return &list[i], nil
		}
	}
	return nil, nil
}

func (p *Paperless) document(ctx context.Context, id int64) (PaperlessDocument, error) {
	var doc PaperlessDocument
	data, err := p.request(ctx, http.MethodGet, fmt.Sprintf("documents/%d/", id), "", nil)
	if err != nil {
		return doc, err
	}
	err = json.Unmarshal(data, &doc)
	return doc, err
}

func (p *Paperless) addTag(ctx context.Context, doc PaperlessDocument, tagID int64) error {
	for _, id := range doc.Tags {
		if id == tagID {
			return nil
		}
	}
	tags := append(append([]int64(nil), doc.Tags...), tagID)
	body, err := json.Marshal(map[string]any{"tags": tags})
	if err != nil {
		return err
	}
	_, err = p.request(ctx, http.MethodPatch, fmt.Sprintf("documents/%d/", doc.ID), "application/json", bytes.NewReader(body))
	return err
}

func number(value any) int64 {
	switch v := value.(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	default:
		return 0
	}
}

// Keep the compiler's API surface explicit: input hashes use SHA-256.
