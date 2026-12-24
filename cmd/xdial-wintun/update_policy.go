package main

// The pipe may only request the exact release independently obtained by
// the service from its compiled-in employee feed.
func approvedRelease(current appVersion, requested, published updateRelease) bool {
	return published.newerThan(current) && published.version == requested.version && published.revision == requested.revision && published.sha256 == requested.sha256 && published.size == requested.size
}

func installerIdentity(rel updateRelease, product, version, label, marker string) bool {
	return product == "XDial" && version == rel.version.dotted() && label == rel.version.label() && marker == "xdial-windows-employee/amd64/"+rel.revision
}
