package permissions

import "embed"

//go:generate sh -c "rm -rf capabilities && mkdir capabilities && cp ../../protocol/capabilities/*.json capabilities/ && rm -f capabilities/catalog.json"
//go:embed capabilities/*.json
var capabilityFiles embed.FS
