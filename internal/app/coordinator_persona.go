package app

import "github.com/kasappeal/Collie/internal/prompts"

// DefaultCoordinatorPersona is the built-in engineering-manager persona,
// used by every project that does not reference a coordinator in the
// registry. The text lives in internal/prompts.
var DefaultCoordinatorPersona = prompts.CoordinatorPersona()
