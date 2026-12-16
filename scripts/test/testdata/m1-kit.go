// Private HTTP probe for m1-kit.sh. Only validated fixture IDs and a locally
// computed blob path go to stdout. Never print requests, responses or errors.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"os"
	"regexp"
	"time"
)

const (
	origin  = "http://127.0.0.1:18761"
	payload = "synthetic evidence for the restart check"
)

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func require(ok bool, label string) {
	if !ok {
		fmt.Fprintln(os.Stderr, "FAIL kit probe", label)
		os.Exit(1)
	}
}

func hash(body []byte) string { return fmt.Sprintf("%x", sha256.Sum256(body)) }

type record struct {
	ID       string
	Title    string
	CaseID   string `json:"case_id"`
	SHA256   string
	Size     int `json:"size_bytes"`
	Error    string
	Valid    bool   `json:"chain_valid"`
	FailedAt string `json:"file_verify_failed_at"`
}

func decode(body []byte) record {
	var item record
	require(json.Unmarshal(body, &item) == nil, "JSON response")
	return item
}

func main() {
	log.SetOutput(io.Discard)
	host, err := os.Hostname()
	require(err == nil && host == "fxm1-kit" && len(os.Args) >= 2, "fixture context")
	jar, err := cookiejar.New(nil)
	require(err == nil, "cookie jar")
	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{},
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	request := func(label, method, path, contentType string, data []byte, want int) ([]byte, http.Header) {
		req, err := http.NewRequest(method, origin+"/api/v1"+path, bytes.NewReader(data))
		require(err == nil, label)
		req.Header.Set("X-Fartex-Request", "1")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := client.Do(req)
		require(err == nil && resp.StatusCode == want, label)
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		require(err == nil && len(body) < 1<<20, label)
		return body, resp.Header
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	link := regexp.MustCompile(`(?m)^Sign in: ` + regexp.QuoteMeta(origin) + `/login#token=([A-Za-z0-9_-]{43})$`).FindSubmatch(input)
	require(err == nil && len(link) == 2, "sign-in link")
	login := fmt.Appendf(nil, `{"token":"%s"}`, link[1])
	request("sign-in", "POST", "/session/login", "application/json", login, 204)
	digest := hash([]byte(payload))
	switch os.Args[1] {
	case "create":
		refused, hdr := request("used link", "POST", "/session/login", "application/json", login, 401)
		require(decode(refused).Error == "link_invalid" && hdr.Get("Set-Cookie") == "", "used link refusal")
		body, _ := request("create case", "POST", "/cases", "application/json", []byte(`{"title":"Restart fixture"}`), 201)
		id := decode(body).ID
		require(uuid.MatchString(id), "case ID")
		var form bytes.Buffer
		writer := multipart.NewWriter(&form)
		file, err := writer.CreateFormFile("file", "sample.bin")
		require(err == nil, "multipart file")
		_, err = io.WriteString(file, payload)
		require(err == nil && writer.Close() == nil, "multipart body")
		body, _ = request("upload", "POST", "/cases/"+id+"/evidence", writer.FormDataContentType(), form.Bytes(), 201)
		item := decode(body)
		require(uuid.MatchString(item.ID) && item.CaseID == id && item.SHA256 == digest && item.Size == len(payload), "uploaded evidence")
		fmt.Println(id + ":" + item.ID)
	case "read", "reject":
		require(len(os.Args) == 4 && uuid.MatchString(os.Args[2]) && uuid.MatchString(os.Args[3]), "fixture IDs")
		id, evidenceID := os.Args[2], os.Args[3]
		path := "/evidence/" + evidenceID
		if os.Args[1] == "reject" {
			body, hdr := request("damaged download", "GET", path+"/content", "", nil, 409)
			require(decode(body).Error == "integrity" && hdr.Get("Content-Disposition") == "", "integrity refusal")
			body, _ = request("custody", "GET", path+"/custody", "", nil, 200)
			report := decode(body)
			require(report.Valid && report.FailedAt != "", "failed verification record")
			break
		}
		body, _ := request("case", "GET", "/cases/"+id, "", nil, 200)
		c := decode(body)
		require(c.ID == id && c.Title == "Restart fixture", "persisted case")
		body, _ = request("evidence", "GET", path, "", nil, 200)
		item := decode(body)
		require(item.ID == evidenceID && item.CaseID == id && item.SHA256 == digest && item.Size == len(payload), "persisted evidence")
		body, hdr := request("download", "GET", path+"/content", "", nil, 200)
		require(hdr.Get("X-Fartex-SHA256") == digest, "download header")
		require(hash(body) == digest, "download digest")
		fmt.Printf("sha256/%s/%s/%s\n", digest[:2], digest[2:4], digest)
	default:
		require(false, "probe mode")
	}
	request("logout", "POST", "/session/logout", "", nil, 204)
}
