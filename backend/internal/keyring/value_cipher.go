package keyring

// These prefixes mark an encrypted value inside stored text. The platform writes
// AES only. SM4 values can still come from data imported from the old system:
// they are recognised so that they are never shown or used as plain text.
const (
	AESValuePrefix = "AESGCM:"
	SM4ValuePrefix = "SM4GCM:"
)
