package decisions

// ProviderTypeSafe and ProviderLocalJev are the providers this package prepares a call for.
// TypeSafe is LiteLLM's typesafe; LocalJev is meteor-llm's own (System One answered by a chat
// model), which takes none of the parameters TypeSafe takes only on opt-in.
const (
	ProviderTypeSafe = "typesafe"
	ProviderLocalJev = "localjev"
)

// Catalog is what LiteLLM's model map says of a model (get_model_info): its mode and the
// capabilities it lists. LiteLLM writes each deployment's model_info into the map under the
// deployment's model (register_deployment_in_model_cost), so a capability one deployment's
// model_info sets is in the map for every deployment of the same model: a caller that serves
// deployments with such model_info passes the map as they leave it.
type Catalog struct {
	// Mode is the model's mode, "" when the map does not list the model.
	Mode string
	// BoxQuestions, AudioInput and VideoInput are supports_box_questions, supports_audio_input and
	// supports_video_input.
	BoxQuestions, AudioInput, VideoInput bool
}

// decisions reports whether mode is a decisions model's (is_decisions_model_mode).
func decisionsMode(mode string) bool { return mode == "decisions" || mode == "evaluation" }

// typeSafeModels are the typesafe models of the model map LiteLLM v1.113.0 bundles
// (model_prices_and_context_window_backup.json), checked against it by testdata/models.json.
var typeSafeModels = map[string]Catalog{
	"jev-latest":  {Mode: "evaluation", BoxQuestions: true},
	"jev-preview": {Mode: "evaluation", BoxQuestions: true},
	"jev-1.14.0":  {Mode: "evaluation", BoxQuestions: true},
	"jev-1.13.0":  {Mode: "evaluation"},
}

// TypeSafeCatalog is what LiteLLM's bundled model map says of typesafe/<model> (model without the
// provider): nothing of a model it does not list.
func TypeSafeCatalog(model string) Catalog { return typeSafeModels[model] }

// Deployment is the deployment a call is routed to, as the decisions call reads it.
type Deployment struct {
	// Provider is ProviderTypeSafe or ProviderLocalJev.
	Provider string
	// Model is the deployment's model as LiteLLM's messages name it: its litellm_params.model,
	// "typesafe/jev-latest".
	Model string
	// UpstreamModel is the model the provider is sent, the model without the provider:
	// "jev-latest".
	UpstreamModel string
	// Mode is the deployment's model_info.mode when it is a string.
	Mode *string
	// SupportsBoxQuestions, SupportsAudioInput and SupportsVideoInput are the deployment's
	// model_info flags of the same names, when they are booleans (a string "true" is no flag).
	SupportsBoxQuestions, SupportsAudioInput, SupportsVideoInput *bool
	// Catalog is what the model map says of UpstreamModel; nil is TypeSafeCatalog's.
	Catalog *Catalog
}

func (d Deployment) catalog() Catalog {
	if d.Catalog != nil {
		return *d.Catalog
	}
	if d.Provider == ProviderTypeSafe {
		return TypeSafeCatalog(d.UpstreamModel)
	}
	return Catalog{}
}

// mediaFlag is a deployment's audio or video flag where it counts: only when the deployment's mode
// (its model_info's, else the model map's) is a decisions mode or unknown
// (_DeploymentCapabilities.decisions_media_flag).
func (d Deployment) mediaFlag(flag *bool) *bool {
	if flag == nil {
		return nil
	}
	mode := d.catalog().Mode
	if d.Mode != nil {
		mode = *d.Mode
	}
	if mode == "" || decisionsMode(mode) {
		return flag
	}
	return nil
}

// support is what a provider takes of a call (decisions/call.py _ResolvedSupport and the
// provider config's supports_* methods).
type support struct {
	assets, boxQuestions, audio, videos bool
}

// resolveSupport is what the deployment takes, given the headers sent upstream.
func resolveSupport(d Deployment, headers []Header) support {
	if d.Provider != ProviderTypeSafe {
		return support{}
	}
	c := d.catalog()
	assets := takesImages(headers)
	box := decisionsMode(c.Mode) && c.BoxQuestions
	if d.SupportsBoxQuestions != nil {
		box = *d.SupportsBoxQuestions
	}
	takes := func(flag *bool, catalog bool) bool {
		if f := d.mediaFlag(flag); f != nil {
			return *f
		}
		return decisionsMode(c.Mode) && catalog
	}
	return support{
		assets:       assets,
		boxQuestions: assets && box,
		audio:        takes(d.SupportsAudioInput, c.AudioInput),
		videos:       takes(d.SupportsVideoInput, c.VideoInput),
	}
}
