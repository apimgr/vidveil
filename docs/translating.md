# Translating VidVeil

VidVeil translations live in `src/common/i18n/locales/`. The English locale
`en.json` is the source for message keys and English text; translators change
values only. The server and CLI embed the same locale files.

## Supported languages

The current embedded locales are English (`en`), Arabic (`ar`), German (`de`),
Spanish (`es`), French (`fr`), Italian (`it`), Japanese (`ja`), and Chinese
(`zh`). This count matches the locale files and the language registry. Arabic
uses right-to-left layout. A language is supported only when its complete
locale file and registry entry are included in the build.

## Translation workflow

- AI translation is expected when the assistant can produce reliable, natural
  text in the language; human translators can refine it at any time. When a
  language is outside the assistant's ability, wait for a human translation
  rather than shipping a guess.
- Keep the same message keys and key order as `en.json`. Translate values, not
  keys. Use UTF-8 JSON, two-space indentation, and no comments or trailing
  commas.
- Preserve every named placeholder exactly, including its braces and spelling.
  Its position may change to fit the language.
- Provide the CLDR plural categories required by the language. English, German,
  Spanish, and French use `one` and `other`; Italian also uses `many` for the
  documented million multiples; Arabic uses `zero`, `one`, `two`, `few`,
  `many`, and `other`.
- Write complete, natural phrases; avoid fragments that depend on concatenation.
  Use a consistent formal register and the language's punctuation conventions.
- Keep HTML out of translation values. Templates supply markup.

## VidVeil terminology

| English term | Guidance |
| --- | --- |
| token | Keep `token`; do not translate it as a coin or token-shaped object. |
| favorites | The user's saved favorites; do not call them pastes or posts. |
| owner | The anonymous owner of private favorites, not an account holder. |
| linked token | A separately revocable token for an API or MCP client. |
| performer | A person identified in a video result; use the same locale term in autocomplete labels and result metadata. |
| rotate / revoke | Keep the meanings distinct: replace a token / invalidate a token. |
| MCP, API, Tor, JSON | Keep protocol and technology names unchanged. |

Keep product and brand names, protocol names, code, filenames, configuration
keys, URLs, and literal values such as `dark` and `auto` unchanged. The DB-IP
attribution link text is also fixed by its license requirement.

## Adding or updating a language

For an existing language, update that locale file only. Keep all keys,
placeholders, and plural categories in parity with English. For a new language:

1. Add a complete locale file named for its lowercase language code.
2. Add its language-registry entry with native name, direction, and CLDR plural
   categories. The registry is the source for the supported set; do not add a
   separate language list to configuration defaults.
3. Add the language to this guide and update the language count/list in the
   README in the same change. The count must match the locale files.
4. Check that long translations wrap at 320, 768, and 1280 px. Review right-to-
   left layout where applicable. Scripts not covered by the system font stack
   also need an appropriate font-stack entry and wrapping review.
5. Run `make test` to check key parity, placeholders, and plural categories.

## Review and credits

Maintainers review placeholder and plural parity, terminology, and layout.
Native-speaker review is welcome but is not required to merge. Translators may
choose a name or handle for credit in the locale file's `meta.translators`;
maintainers then update this guide and the README when the translation is
merged. No credit is added without the translator's choice.
