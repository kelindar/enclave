package main

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/components/model"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/httpwire"
)

func newModel(ctx context.Context, temperature *float32) (model.ToolCallingChatModel, error) {
	url := strings.TrimSpace(os.Getenv("ENCLAVE_MODEL_URL"))
	name := strings.TrimSpace(os.Getenv("ENCLAVE_MODEL_NAME"))
	if url == "" || name == "" {
		return nil, errors.New("ENCLAVE_MODEL_URL and ENCLAVE_MODEL_NAME are required")
	}
	value := os.Getenv("ENCLAVE_MODEL_TOKEN")
	if os.Getenv("ENCLAVE_MODEL_EXTERNAL") == "true" {
		value = ""
	}
	header, value := httpwire.CredentialHeader(os.Getenv("ENCLAVE_MODEL_HEADER"), value)
	headers := []acp.HttpHeader{{Name: header, Value: value}}
	if !strings.EqualFold(header, "Authorization") {
		headers = append(headers, acp.HttpHeader{Name: "Authorization", Value: ""})
	}
	client, err := endpointClient(url, headers)
	if err != nil {
		return nil, errors.New("invalid model endpoint")
	}
	config := &openai.ChatModelConfig{BaseURL: url, Model: name, Temperature: temperature, HTTPClient: client}
	return openai.NewChatModel(ctx, config)
}
