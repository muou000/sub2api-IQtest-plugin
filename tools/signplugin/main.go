package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

func main() {
	keyFile := flag.String("key", "", "Ed25519 seed file; generate if absent")
	manifestFile := flag.String("manifest", "", "manifest.json file to sign")
	flag.Parse()
	if *keyFile == "" || *manifestFile == "" {
		log.Fatal("-key and -manifest are required")
	}
	key, err := readOrCreateKey(*keyFile)
	if err != nil {
		log.Fatal(err)
	}
	manifest, err := os.ReadFile(*manifestFile)
	if err != nil {
		log.Fatal(err)
	}
	publicKey := key.Public().(ed25519.PublicKey)
	fingerprint := sha256.Sum256(publicKey)
	keyID := fmt.Sprintf("sub2api-iqtest-%x", fingerprint[:8])
	output := struct {
		Algorithm string `json:"algorithm"`
		KeyID     string `json:"key_id"`
		Signature string `json:"signature"`
		PublicKey string `json:"public_key"`
	}{
		Algorithm: "ed25519", KeyID: keyID,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)),
		PublicKey: base64.StdEncoding.EncodeToString(publicKey),
	}
	if err := json.NewEncoder(os.Stdout).Encode(output); err != nil {
		log.Fatal(err)
	}
}

func readOrCreateKey(path string) (ed25519.PrivateKey, error) {
	seed, err := os.ReadFile(path)
	if err == nil {
		if len(seed) != ed25519.SeedSize {
			return nil, errors.New("invalid Ed25519 seed file length")
		}
		return ed25519.NewKeyFromSeed(seed), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	seed = make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := file.Write(seed); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
