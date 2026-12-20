// Package secure restricts files that hold credentials or upload history to
// their owner.
package secure

// OwnerOnly restricts an existing file to its owner: mode 0600 on Unix, an
// ACL granting only the current user full control on Windows (as the
// PowerShell version's Protect-FileAcl does). Missing files and file systems
// without permissions (FAT, exFAT) are ignored.
func OwnerOnly(path string) { ownerOnly(path) }
