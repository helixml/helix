package controller

import (
	"encoding/json"
	"testing"

	openai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/require"
)

func TestSetSystemPrompt_ReplacesArrayFormSystemMessage(t *testing.T) {
	req := openai.ChatCompletionRequest{
		Messages: []openai.ChatCompletionMessage{
			{
				Role:         openai.ChatMessageRoleSystem,
				MultiContent: []openai.ChatMessagePart{{Type: openai.ChatMessagePartTypeText, Text: "Be brief."}},
			},
			{Role: openai.ChatMessageRoleUser, Content: "hi"},
		},
	}

	out := setSystemPrompt(&req, "You are a helpful assistant.")

	require.Equal(t, "You are a helpful assistant.", out.Messages[0].Content)
	require.Nil(t, out.Messages[0].MultiContent)
	_, err := json.Marshal(out)
	require.NoError(t, err)
}
