//go:build !testfake

package main

import "googleunlimited/internal/uploader"

// testUploader is nil in release builds: uploads always go to Google Photos.
func testUploader() uploader.Uploader { return nil }
