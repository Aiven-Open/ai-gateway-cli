# Screens

Rules for screens built on `page` (`internal/cli/screen.go`). A screen supplies only its words; the page draws the logo, colours, spacing and highlighting.

## Rules

- One heading that says what is happening.
- At most one question per screen.
- The recommended choice first and highlighted.
- Short labels. Longer explanations only on request.
- The same key hints line at the bottom.
- A `page` runs in the terminal's alternate screen and, when it ends, leaves the terminal as it was plus a short summary; plain mode never switches screens.

## Layout

```
[logo]                                        <Heading>

  ▌ <Question>
  ▌ <Line under the question>
  ▌
  ▌ › <Recommended choice>  <detail>  <note>
  ▌   <Other choice>        <detail>

                 Enter choose  ·  Esc back
```

The page is `pageCols` wide, centred in the window both ways, with its panel inset inside; a smaller window fits the page to it and a taller page scrolls, with its hints fixed on the last row under a `↓ N more` line. Every element is optional.

A screen adds rows of its own as a `part` (`rows(p, width)`), which the page places, styles, scrolls and redraws like its own. Build parts from the template's seg constructors and `profile.marks`, never from raw escapes.

## Terminals

The terminal profile (`profile.go`) is read once per page and each part falls back on its own per missing capability: image protocol, brand colours (`tokens.go` tones, else the terminal's own palette), colour depth, UTF-8 (`asciiMarks` otherwise) and background. `--plain`, a nonempty `NO_COLOR`, `TERM=dumb` and redirected output print the same words as plain lines with no styling, no cursor motion and no alternate screen, and the screen asks through numbered prompts, as [reference.md](reference.md) says.
