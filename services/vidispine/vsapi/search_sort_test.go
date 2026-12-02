package vsapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchItems_SortsAndPages(t *testing.T) {
	var body, query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body, query = string(b), r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":2,"item":[{"id":"VX-2"},{"id":"VX-1"}]}`))
	}))
	t.Cleanup(server.Close)
	client := NewClient(testConfig{baseURL: server.URL, username: "user", password: "pass"})

	result, err := client.SearchItems(ItemSearchParams{
		MediaTypes: []string{"video"}, First: 101, Number: 100, SortField: "created", SortDescending: true,
	})
	require.NoError(t, err)

	assert.Contains(t, body, "<field><name>mediaType</name><value>video</value></field><sort><field>created</field><order>descending</order></sort>")
	assert.Contains(t, query, "first=101")
	assert.Contains(t, query, "number=100")
	require.Len(t, result.Items, 2)
	assert.Equal(t, "VX-2", result.Items[0].ID)
}

func TestSearchItems_NoSortLeavesItOut(t *testing.T) {
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":0}`))
	}))
	t.Cleanup(server.Close)
	client := NewClient(testConfig{baseURL: server.URL, username: "user", password: "pass"})

	_, err := client.SearchItems(ItemSearchParams{Text: "x"})
	require.NoError(t, err)
	assert.NotContains(t, body, "<sort>")
}
