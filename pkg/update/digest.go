package update

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// downloadAsset downloads a release asset and verifies its checksum.
func downloadAsset(a *Assets) ([]byte, error) {
	b, err := httpGetBody(a.BrowserDownloadURL)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	if err := a.verify(sum[:]); err != nil {
		return nil, err
	}
	return b, nil
}

// verify compares the SHA-256 of a download with the checksum GitHub publishes
// for the asset. A release without a checksum is refused as well, since there
// is nothing to check the download against.
func (a *Assets) verify(sum []byte) error {
	want, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(a.Digest)), "sha256:")
	if !ok {
		return fmt.Errorf("%s has no SHA-256 checksum to verify the download with; nothing was installed", a.Name)
	}
	if got := hex.EncodeToString(sum); got != want {
		return fmt.Errorf("%s does not match its published checksum (the download may be damaged); nothing was installed, please try again", a.Name)
	}
	return nil
}
