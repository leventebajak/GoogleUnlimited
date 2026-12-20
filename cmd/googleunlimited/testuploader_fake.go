//go:build testfake

package main

import (
	"os"
	"time"

	"googleunlimited/internal/uploader"
)

// Test builds (go build -tags testfake) upload to a fake when GU_FAKE_UPLOAD=1,
// so the end-to-end test never contacts Google. Release builds do not contain this.
func testUploader() uploader.Uploader {
	if os.Getenv("GU_FAKE_UPLOAD") != "1" {
		return nil
	}
	return &uploader.Fake{BytesPerSecond: 4 << 20, Pause: 200 * time.Millisecond}
}
