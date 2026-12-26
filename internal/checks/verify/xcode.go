package verify

import (
	"os"
	"path/filepath"
	"regexp"
)

// XcodeApp is an installed Xcode.
type XcodeApp struct{ Path, Version, Build string }

// Probe is the text that `xcodebuild -version` gives, on one line. A key holds it.
func (a XcodeApp) Probe() string { return "Xcode " + a.Version + " Build version " + a.Build }

// DeveloperDir is the value of DEVELOPER_DIR for this app.
func (a XcodeApp) DeveloperDir() string { return filepath.Join(a.Path, "Contents", "Developer") }

var (
	plistVersion = regexp.MustCompile(`<key>CFBundleShortVersionString</key>\s*<string>([^<]+)</string>`)
	plistBuild   = regexp.MustCompile(`<key>ProductBuildVersion</key>\s*<string>([^<]+)</string>`)
)

// BundleVersion gives CFBundleShortVersionString of an XML property list, or "".
func BundleVersion(plist []byte) string {
	if m := plistVersion.FindSubmatch(plist); m != nil {
		return string(m[1])
	}
	return ""
}

// FindXcodeApps lists /Applications/Xcode*.app with the version of each.
func FindXcodeApps() []XcodeApp {
	paths, _ := filepath.Glob("/Applications/Xcode*.app")
	var apps []XcodeApp
	for _, p := range paths {
		b, err := os.ReadFile(filepath.Join(p, "Contents", "version.plist"))
		if err != nil {
			continue
		}
		v, bld := BundleVersion(b), plistBuild.FindSubmatch(b)
		if v == "" || bld == nil {
			continue
		}
		apps = append(apps, XcodeApp{Path: p, Version: v, Build: string(bld[1])})
	}
	return apps
}
