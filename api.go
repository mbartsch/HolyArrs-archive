package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

type api struct {
	base, token string
	client      *http.Client
}

func (a api) call(ctx context.Context, method, path string, input, output any) (int, error) {
	var body []byte
	if input != nil {
		var err error
		body, err = json.Marshal(input)
		if err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("cannot create HolyArrs request")
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := a.client.Do(req)
	if err != nil {
		return 0, errors.New("HolyArrs request failed")
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 || response.StatusCode < 200 {
		return response.StatusCode, fmt.Errorf("HolyArrs returned HTTP %d", response.StatusCode)
	}
	if response.StatusCode != http.StatusNoContent && output != nil {
		return response.StatusCode, readJSON(response.Body, output)
	}
	return response.StatusCode, nil
}

func readJSON(reader io.Reader, output any) error {
	const maximum = 16 << 20
	b, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil || len(b) > maximum {
		return errors.New("JSON response unreadable or too large")
	}
	if err := json.Unmarshal(b, output); err != nil {
		return errors.New("invalid JSON response")
	}
	return nil
}
