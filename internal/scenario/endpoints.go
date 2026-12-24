package scenario

import "slices"

// Endpoint names used in matching and configuration.
const (
	// existing wire surfaces
	EndpointChat            = "chat.completions"
	EndpointResponses       = "responses"
	EndpointMessages        = "messages"
	EndpointCount           = "count_tokens"
	EndpointModels          = "models"
	EndpointImageGeneration = "images.generations" // OpenAI POST /v1/images/generations
	EndpointImageEdit       = "images.edits"       // OpenAI POST /v1/images/edits
	EndpointSpeech          = "audio.speech"       // /v1/audio/speech and /api/v1/audio/speech
	EndpointTranscription   = "audio.transcriptions"
	EndpointACPPrompt       = "acp.prompt"

	// OpenRouter modality surfaces
	EndpointImages        = "images"              // POST /api/v1/images (+ /api/v1/images/generations alias)
	EndpointImagesJobs    = "images.jobs"         // POST /api/v1/images/jobs
	EndpointImagesJob     = "images.jobs.get"     // GET /api/v1/images/jobs/{jobId}
	EndpointImagesContent = "images.jobs.content" // GET /api/v1/images/jobs/{jobId}/content (FakeAgents extension)
	EndpointVideos        = "videos"              // POST /api/v1/videos
	EndpointVideo         = "videos.get"          // GET /api/v1/videos/{jobId}
	EndpointVideoContent  = "videos.content"      // GET /api/v1/videos/{jobId}/content
	EndpointSpeechJobs    = "audio.speech.jobs"
	EndpointSpeechJob     = "audio.speech.jobs.get"
	EndpointSpeechContent = "audio.speech.jobs.content" // FakeAgents extension
	EndpointEmbeddings    = "embeddings"
	EndpointRerank        = "rerank"
	EndpointDecisions     = "decisions"   // POST /api/alpha/decisions
	EndpointSystemOne     = "systemone"   // POST /api/v1/systemone
	EndpointExtractions   = "extractions" // POST /api/alpha/extractions
)

// Endpoints lists every canonical endpoint name.
func Endpoints() []string {
	return []string{
		EndpointChat,
		EndpointResponses,
		EndpointMessages,
		EndpointCount,
		EndpointModels,
		EndpointImageGeneration,
		EndpointImageEdit,
		EndpointSpeech,
		EndpointTranscription,
		EndpointACPPrompt,
		EndpointImages,
		EndpointImagesJobs,
		EndpointImagesJob,
		EndpointImagesContent,
		EndpointVideos,
		EndpointVideo,
		EndpointVideoContent,
		EndpointSpeechJobs,
		EndpointSpeechJob,
		EndpointSpeechContent,
		EndpointEmbeddings,
		EndpointRerank,
		EndpointDecisions,
		EndpointSystemOne,
		EndpointExtractions,
	}
}

// ValidEndpoint reports whether name is a canonical endpoint.
func ValidEndpoint(name string) bool {
	return slices.Contains(Endpoints(), name)
}

// Dialects lists the provider dialects a scenario can match. The dialect
// package owns their definitions; a test keeps the two in step.
func Dialects() []string {
	return []string{
		"venice", "xai", "deepinfra", "nanogpt", "siliconflow", "byteplus", "aimlapi", "ppq",
		"vercel", "kilo", "pollinations", "requesty", "electronhub", "aihubmix",
		"mistral", "deepseek", "zai", "meta", "minimax", "moonshot",
	}
}
