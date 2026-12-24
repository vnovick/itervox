package config

// Fault signatures (#390): the built-in, deliberately conservative lists
// agent.provider_error_patterns, agent.network_error_patterns,
// agent.disk_error_patterns and agent.forge_error_patterns default to. Each
// is a case-insensitive substring of a failed run's terminal error line. A
// pattern here must name a fault outside the run: a phrase an agent's own
// broken code or test could print (a bare "500", "connection refused",
// "no such host") is left out, so a run's own failure is never classed as
// exogenous by default.
var (
	DefaultProviderErrorPatterns = []string{
		"api error: 500", "api error: 502", "api error: 503", "api error: 504", "api error: 529",
		"overloaded_error",
		"unexpected status 500", "unexpected status 502", "unexpected status 503", "unexpected status 504",
	}
	DefaultNetworkErrorPatterns = []string{
		"temporary failure in name resolution", "could not resolve host", "network is unreachable",
		"connection reset by peer", "tls handshake timeout",
	}
	DefaultDiskErrorPatterns = []string{
		"no space left on device", "enospc", "disk quota exceeded",
	}
	DefaultForgeErrorPatterns = []string{
		"could not read from remote repository", "the remote end hung up unexpectedly",
		"the requested url returned error: 5", "rpc failed; http 5",
	}
)
