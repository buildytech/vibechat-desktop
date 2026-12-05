Minimal import-detection fixtures, built from the public trees of the current starter
ZIPs (not the full archives; no secrets, no lock hashes).

- fastyrusty-starter: github.com/fastyrusty/starter @ ab4f44a6813babbf1aab56a8241b8c2ea0fb6fdc
- fastygo-laravel-starter: github.com/fastygo/laravel-starter @ 8090cafa9dbd912e2d596b5a27698d0b7fa2727d

`ui8kit.lock.json` keeps the real `lockVersion` and `cli` and an empty `items` map (the
full lock is ~150 kB of content hashes and is not used by Detect).
