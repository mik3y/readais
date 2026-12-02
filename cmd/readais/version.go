package main

// version is the release this code belongs to: the most recent one, or the
// one about to be made. It is the single place the version is recorded, and
// is rewritten by `make bump`, which also creates the matching git tag
// (this value with a "v" in front).
const version = "0.5.0"

// build describes exactly what was built, as `git describe` puts it. It is
// set by the Makefile, and is empty for a plain `go build`.
var build = ""

// versionString is what `readais -version` prints. A build made from a
// release's tag is just that version; anything else also says how far from
// the tag it is.
func versionString() string {
	if build == "" || build == "v"+version {
		return version
	}
	return version + " (build " + build + ")"
}
