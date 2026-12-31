package buildinfo

// Preview packages override the installer version at link time.
var Version = "0.1.8"

// PreviewURL is the channel directory. Regular builds use GitHub releases.
var PreviewURL string
