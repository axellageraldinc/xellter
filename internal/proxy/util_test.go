package proxy

import "testing"

func TestFindUsage(t *testing.T) {
	tests := []struct {
		name   string
		chunks [][]byte
		want   usage
	}{
		{
			name: "openai chat",
			chunks: [][]byte{
				[]byte(`{"usage":{"prompt_tokens":1000,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":400}}}`),
			},
			want: usage{in: 1000, out: 50, cached: 400},
		},
		{
			name: "openai responses",
			chunks: [][]byte{
				[]byte(`{"usage":{"input_tokens":1000,"output_tokens":50,"input_tokens_details":{"cached_tokens":400}}}`),
			},
			want: usage{in: 1000, out: 50, cached: 400},
		},
		{
			name: "anthropic non-stream with cache read and creation",
			chunks: [][]byte{
				[]byte(`{"usage":{"input_tokens":386,"cache_creation_input_tokens":120,"cache_read_input_tokens":33363,"output_tokens":8}}`),
			},
			want: usage{in: 33869, out: 8, cached: 33363},
		},
		{
			name: "anthropic 100% cached",
			chunks: [][]byte{
				[]byte(`{"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":31696,"output_tokens":1996}}`),
			},
			want: usage{in: 31696, out: 1996, cached: 31696},
		},
		{
			name: "anthropic stream head and tail",
			chunks: [][]byte{
				[]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":420,\"cache_creation_input_tokens\":0,\"cache_read_input_tokens\":33582,\"output_tokens\":1}}}\n\n"),
				[]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":8}}\n\n"),
			},
			want: usage{in: 34002, out: 8, cached: 33582},
		},
		{
			name: "gemini",
			chunks: [][]byte{
				[]byte(`{"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":50,"cachedContentTokenCount":400}}`),
			},
			want: usage{in: 1000, out: 50, cached: 400},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := findUsage(tc.chunks...)
			if got != tc.want {
				t.Fatalf("findUsage() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
