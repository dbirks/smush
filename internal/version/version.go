package version

var Version = "0.1.0-dev"
var Commit = "unknown"
var ProtocolVersion = 1
var SDKVersion = "0.1.0"
var RuntimeVersion = "1.0.0"

func Info() map[string]any {
	return map[string]any{"version": Version, "commit": Commit, "protocolVersion": ProtocolVersion, "sdkVersion": SDKVersion, "runtimeVersion": RuntimeVersion}
}
