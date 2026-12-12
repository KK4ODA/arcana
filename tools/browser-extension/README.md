# Add to Arcana (browser extension)

Adds an **Add to Arcana** button to item pages on archive.org. Pressing it
suggests the item to your Arcana; the owner accepts or dismisses it under
*Discover → Internet Archive*, and Arcana checks the item's license, media
type and access before anything is downloaded (ADR-0031).

It works in Chrome, Edge and other Chromium browsers, and Firefox 121 or
newer. Manifest V3, no build step, no dependencies.

## Install from this folder

- **Chrome / Edge**: open `chrome://extensions`, turn on *Developer mode*,
  choose *Load unpacked* and pick this folder.
- **Firefox**: open `about:debugging#/runtime/this-firefox`, choose *Load
  Temporary Add-on* and pick `manifest.json`. For a permanent install, sign
  the folder with `web-ext sign` (Mozilla's tool).

## Pair it

1. Open the extension's options (click its toolbar button).
2. Enter Arcana's address as you open it in the browser, for example
   `http://arcana.local:8470`, and press *Pair*. The browser asks to let
   the extension reach that address; it asks for no other site.
3. In Arcana, open *Settings → Integrations*, check the code matches and
   approve. The extension receives a token with the `library:queue` scope
   only: it can suggest items and nothing else.

## What it sends

Only the item's identifier and the page title, to the Arcana you paired
with, when you press the button. It reads nothing else on archive.org and
sends nothing anywhere else. Forget the pairing in the options and revoke
the token in Arcana to disconnect.
