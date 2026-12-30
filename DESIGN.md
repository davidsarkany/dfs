---
version: alpha
name: DFS
description: Calm, plain web interface of a small self-hosted file sharing service, in the Swiss style. One column, black on white, one petrol accent, straight corners, lines instead of boxes, light and dark by the system.
colors:
  light:
    primary: "#0f6b66"
    copper: "#99502d"
    primary-strong: "#0a504c"
    on-primary: "#ffffff"
    text: "#111111"
    muted: "#595959"
    page: "#ffffff"
    surface: "#ffffff"
    sunken: "#f2f2f2"
    soft: "#f2f2f2"
    line: "#d4d4d4"
    border: "#707070"
    good: "#dcf1e2"
    bad: "#a1261e"
    bad-soft: "#fbe6e3"
    backdrop: "rgb(0 0 0 / 0.5)"
  dark:
    primary: "#6fcbc2"
    copper: "#eca577"
    primary-strong: "#9be0d9"
    on-primary: "#111111"
    text: "#f2f2f2"
    muted: "#a8a8a8"
    page: "#111111"
    surface: "#1a1a1a"
    sunken: "#0a0a0a"
    soft: "#262626"
    line: "#3a3a3a"
    border: "#8c8c8c"
    good: "#1b3a26"
    bad: "#ffa097"
    bad-soft: "#43201d"
    backdrop: "rgb(0 0 0 / 0.5)"
typography:
  display:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 3rem
    fontWeight: 700
    lineHeight: 1.15
    letterSpacing: -0.02em
  headline-lg:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 2rem
    fontWeight: 700
    lineHeight: 1.15
    letterSpacing: -0.02em
  headline-md:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 1.5rem
    fontWeight: 700
    lineHeight: 1.15
    letterSpacing: -0.02em
  headline-sm:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 1.25rem
    fontWeight: 700
    lineHeight: 1.15
    letterSpacing: -0.02em
  body:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 1rem
    fontWeight: 400
    lineHeight: 1.5
  body-strong:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 1rem
    fontWeight: 700
    lineHeight: 1.5
  small:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 0.875rem
    fontWeight: 400
    lineHeight: 1.5
  small-strong:
    fontFamily: '"Helvetica Neue", Helvetica, Arial, sans-serif'
    fontSize: 0.875rem
    fontWeight: 700
    lineHeight: 1.5
rounded:
  none: 0
lines:
  edge: 1px
  rule: 2px
spacing:
  xs: 0.25rem
  sm: 0.5rem
  md: 0.75rem
  lg: 1rem
  xl: 1.5rem
  xxl: 2rem
  section: 3.5rem
  check-offset: 0.125rem
  icon-inset: 0.375rem
  ticket-gap: 0.375rem
  card-top: clamp(1rem, 10vh, 7rem)
  page-width: 68.5rem
  panel-width: 28rem
  card-width: 27rem
  form-width: 30rem
sizes:
  control: 2.75rem
  control-small: 2.25rem
  control-large: 3rem
  check: 1.25rem
  bar: 0.5rem
  bar-small: 0.25rem
states:
  focus: 3px
  focus-gap: 2px
  dragging: 4px
  disabled: 0.55
motion:
  panel-enter:
    duration: 150ms
    delay: 0ms
    timingFunction: ease-out
  bar-change:
    duration: 300ms
    delay: 0ms
    timingFunction: ease
components:
  button:
    backgroundColor: "{colors.light.surface}"
    textColor: "{colors.light.text}"
    typography: "{typography.body}"
    rounded: "{rounded.none}"
    padding: 0.25rem 1rem
    height: "{sizes.control}"
  button-hover:
    backgroundColor: "{colors.light.soft}"
    textColor: "{colors.light.text}"
  button-main:
    backgroundColor: "{colors.light.primary}"
    textColor: "{colors.light.on-primary}"
    typography: "{typography.body-strong}"
    rounded: "{rounded.none}"
    padding: 0.25rem 1rem
    height: "{sizes.control}"
  button-main-hover:
    backgroundColor: "{colors.light.primary-strong}"
    textColor: "{colors.light.on-primary}"
  button-main-dark:
    backgroundColor: "{colors.dark.primary}"
    textColor: "{colors.dark.on-primary}"
  button-main-dark-hover:
    backgroundColor: "{colors.dark.primary-strong}"
    textColor: "{colors.dark.on-primary}"
  button-bad:
    backgroundColor: "{colors.light.surface}"
    textColor: "{colors.light.bad}"
    rounded: "{rounded.none}"
    height: "{sizes.control}"
  button-bad-hover:
    backgroundColor: "{colors.light.bad-soft}"
    textColor: "{colors.light.bad}"
  button-link:
    textColor: "{colors.light.primary}"
    padding: 0.25rem 0
  input:
    backgroundColor: "{colors.light.surface}"
    textColor: "{colors.light.text}"
    typography: "{typography.body}"
    rounded: "{rounded.none}"
    padding: 0.5rem 0.75rem
    height: "{sizes.control}"
  drop-field:
    backgroundColor: "{colors.light.soft}"
    textColor: "{colors.light.text}"
    rounded: "{rounded.none}"
    padding: 1.5rem 1.5rem 0.75rem
  box:
    textColor: "{colors.light.text}"
    borderTop: "{lines.edge} solid {colors.light.line}"
    padding: 1rem 0 0
  list:
    textColor: "{colors.light.text}"
    borderTop: "{lines.rule} solid {colors.light.text}"
    borderBottom: "{lines.edge} solid {colors.light.line}"
  card:
    textColor: "{colors.light.text}"
    width: "{spacing.card-width}"
  panel:
    backgroundColor: "{colors.light.surface}"
    textColor: "{colors.light.text}"
    width: "{spacing.panel-width}"
  notice:
    backgroundColor: "{colors.light.good}"
    textColor: "{colors.light.text}"
    rounded: "{rounded.none}"
    padding: 0.75rem 1rem
  notice-dark:
    backgroundColor: "{colors.dark.good}"
    textColor: "{colors.dark.text}"
  error:
    backgroundColor: "{colors.light.bad-soft}"
    textColor: "{colors.light.text}"
    rounded: "{rounded.none}"
    padding: 0.75rem 1rem
  error-dark:
    backgroundColor: "{colors.dark.bad-soft}"
    textColor: "{colors.dark.text}"
  tag:
    backgroundColor: "{colors.light.sunken}"
    textColor: "{colors.light.text}"
    typography: "{typography.small}"
    rounded: "{rounded.none}"
    padding: 0 0.5rem
  tag-bad:
    backgroundColor: "{colors.light.bad-soft}"
    textColor: "{colors.light.bad}"
    typography: "{typography.small-strong}"
    rounded: "{rounded.none}"
  tag-bad-dark:
    backgroundColor: "{colors.dark.bad-soft}"
    textColor: "{colors.dark.bad}"
  link-box:
    backgroundColor: "{colors.light.sunken}"
    textColor: "{colors.light.text}"
    rounded: "{rounded.none}"
  file-kind:
    backgroundColor: "{colors.light.copper}"
    textColor: "{colors.light.page}"
    typography: "{typography.small-strong}"
    width: max-content
    minWidth: 3.75rem
    height: 4.75rem
  file-kind-dark:
    backgroundColor: "{colors.dark.copper}"
    textColor: "{colors.dark.page}"
  bar:
    backgroundColor: "{colors.light.line}"
    rounded: "{rounded.none}"
    height: "{sizes.bar}"
---

# DFS design

This describes the interface as it is built. The rules are in
`@internal/server/static/style.css`, the pages in `internal/server/templates/`. If this file
and the stylesheet differ, one of them is wrong: correct it in the same change.

## Overview

DFS is a tool for a few trusted people who upload files and hand out links, and for
Recipients who only want to download one. It should feel **calm, plain and dependable**: it
says what is happening, in words, and gets out of the way.

The look is **Minimalism in the Swiss style**: black on white, one typeface in two weights, sizes
that differ clearly, everything flush left on one edge, lines and white space instead of boxes, and
no decoration.

- **One column.** Everything is in one readable order, from what is done most often to what is
  looked up: the field for uploads, then the Uploads, then the Files.
- **One action colour.** Petrol marks actions and progress. Copper identifies the file on the
  Download Page. Other colours are neutral apart from `good` and `bad`.
- **Words before pictures.** Icons stand beside a text. The only button with an icon alone is
  the one that closes the panel, and it has a name for screen readers.
- **The same for everybody.** Light and dark follow the system, there is no switch. English
  and Hungarian, phones and large screens, mouse, keyboard and screen reader count equally.

There is no frontend framework, no npm, and nothing from other servers: no web fonts, no icon
fonts, no images from elsewhere.

## Colors

Each color exists in a `light` and a `dark` group with the same names. The stylesheet has them as
custom properties and switches with `prefers-color-scheme`, so rules use only the property and
never a value of one mode. The other tokens are custom properties too, see "Tokens in the
stylesheet". The tokens under `components` show the light mode; the dark mode uses the color with
the same name.

| Token | Custom property | For |
| --- | --- | --- |
| `primary` | `--accent` | The main button, links, the filled part of bars, the focus frame, the edge of the drop field |
| `primary-strong` | `--accent-strong` | The main button under the pointer |
| `on-primary` | `--on-accent` | Text on the two above |
| `text` | `--text` | All normal text and the rule at the beginning of something |
| `copper` | `--copper` | The sheet on the Download Page, with the file kind in `page` |
| `muted` | `--muted` | What explains or is less important: rules under fields, titles of columns, exact times |
| `page` | `--page` | The background of the page |
| `surface` | `--surface` | Fields, buttons, the panel. In light mode it is the same as `page` |
| `sunken` | `--sunken` | Tags, and the box around a link |
| `soft` | `--soft` | The drop field, the file ticket and buttons under the pointer |
| `line` | `--line` | Lines between rows, and the empty part of bars |
| `border` | `--border` | The edge of fields and buttons, which has to be easy to see |
| `good` | `--good` | The background of a notice that something is done |
| `bad` | `--bad` | Text and edge of what deletes, of "Expired" and "Content missing", of a wrong field, and a bar that is nearly empty |
| `bad-soft` | `--bad-soft` | The background of errors and of the tags "Expired" and "Content missing" |
| `backdrop` | `--backdrop` | What darkens the page behind the panel, the same in both modes |

**Contrast.** WCAG 2.2 AA in both modes: at least 4.5:1 for text and 3:1 for the edges of
controls. The lowest values now are 5.29:1 for text (`primary` on `bad-soft`, light) and 4.42:1
for edges (`border` on `soft` and on `sunken`, light). Check a new pair in both modes before using
it. `line` is too weak for the edge of a control and is not meant for that.

**Color is never the only sign.** An Expired File has the word "Expired", a bar has a text
beside it, a wrong field has a message.

### Tokens in the stylesheet

All tokens are custom properties at the top of the stylesheet:

| Tokens | Custom properties |
| --- | --- |
| `typography` | `--font`; `--size-display`, `--size-headline-lg`, `-md`, `-sm`, `--size-body`, `--size-small`; `--weight-normal`, `--weight-strong`; `--leading`, `--leading-headline`, `--tracking-headline` |
| `rounded` | `--radius` |
| `lines` | `--edge`, `--rule` |
| `spacing` | `--space-xs` to `--space-xxl`, `--space-section`; `--check-offset`, `--icon-inset`, `--ticket-gap`, `--card-top`; `--page-width`, `--panel-width`, `--card-width`, `--form-width` |
| `sizes` | `--control`, `--control-small`, `--control-large`, `--check`, `--bar`, `--bar-small` |
| `states` | `--focus`, `--focus-gap`, `--dragging`, `--disabled` |
| `motion` | `--time-panel`, `--ease-panel`, `--time-bar`; bars use `ease`, the default of CSS |

Not in tokens are the breakpoints, because media queries cannot read custom properties, the sizes of
icons and of the sheet on the Download Page, the distance of underlines, and a few widths and heights
that belong to one place only.

## Typography

One family: `"Helvetica Neue", Helvetica, Arial, sans-serif`, whatever of it the device has. It
loads nothing. Arial has only two weights, so there are only two here: 400 and 700. Hierarchy
comes from size and weight, not from color, and there are few sizes, clearly apart.

- **display:** only "Drop files here". 2rem on small screens.
- **headline-lg:** the title of a page. 1.5rem on small screens. The start page has one only for
  screen readers.
- **headline-md:** the title of the list on the start page and of a card, and the filename at the top
  of the panel.
- **headline-sm:** parts of a page, groups of fields in the panel, and "DFS" in the head.
- **body:** everything else. Fields never have less than 1rem, because phones zoom in on
  smaller ones.
- **body-strong:** names of fields, main buttons, and the names of Files and Uploads in lists.
- **small:** explanations and other muted text, second lines in the list, titles of columns, and tags.
- **small-strong:** the kind on the sheet of the Download Page, the tags "Expired" and "Content
  missing", and the username in the head.

All headlines are set tight: 1.15 between the lines and -0.02em between the letters.

Filenames are set as they are, also inside a sentence: spaces are kept, and long ones break
anywhere instead of making the page wider. They are in `<bdi>`, because they can be in any
script. In a table, sizes, buttons and the small times do not break; the upload time can, between
date and time. In the blocks of small screens, all times can.

## Layout

One column of at most `page-width`, centered, with `xl` at the sides, and `lg` on small screens.
Everything in it begins at the same left edge, also what is in a list or a table. All gaps come from
the `spacing` scale: `sm` to `md` in a group, `xl` between parts, `section` above the list of Files
and above other new subjects (2.5rem on small screens).

In the table of Files, the first line of every cell is in line with the text of the buttons, however
many lines the others have.

- **Start page:** the drop field, the Uploads, then the Files. The used and free storage are
  below the title of the Files, and what the User Limits allow is beside that if there is room.
- **Panel:** at the right edge, over the page, as high as the window. Its head and its foot
  with "Save changes" stay, and the middle scrolls. Uploads go on behind it.
- **Card:** a page with only one thing on it, for Recipients, for signing in and for messages:
  `card-width`, centered horizontally, with its content flush left. The Download Page and
  sign-in page also center the card vertically in the window. If space is short, the card
  starts below the header and the page can scroll. Message cards stay in the upper part of the window.
  A card has neither a background nor an edge.
- **Forms:** at most `form-width`, one field below the other. Only the fields in the drop field
  stand beside each other if there is room.

**Small screens.** Two breakpoints, chosen by what the content needs:

- Up to `66rem`: every row of a table becomes a block with two columns, with lines between them.
  Values that need the title of their column get it above them; names, roles and states speak for
  themselves. Nothing is left out. Sorting stays as a line of links above them.
- Up to `40rem`: the actions of an Upload go below it, the panel gets smaller margins, and the two
  largest sizes of text and `section` get smaller values. The panel fills the width as soon as the
  screen is narrower than `panel-width`.
- In a window lower than `34rem`, the whole panel scrolls.

No page is wider than the screen from 320 px on, also with the longest filename.

## Elevation & Depth

The page is flat. **Lines** divide it, not boxes, and there are no shadows. The two lines have a
meaning:

- `rule`, 2px in `text`, begins something: below the head of a page, above a list or a table. There
  is none below the head if only "DFS" stands in it: on the Download Page, for signing in, and on
  other pages without the navigation.
- `edge`, 1px in `line`, divides what is in it: rows, parts of a page, the end of a list.

Only a few things have a background of their own: the drop field and file ticket (`soft`), tags and the box around
a link (`sunken`), and messages (`good`, `bad-soft`).

Two things lie over the page. The notice at the lower edge of the window has a `rule` around it. The
panel has neither an edge nor a shadow; the page behind it is darkened with `backdrop`.

## Shapes

All corners are straight. Only what the browser draws itself can have others, like check boxes and
radio buttons.

The drop field has a dashed outline. The file ticket has a single dashed line along its bottom.
A copper sheet with one corner cut off stands for a file on the Download Page and has its kind on
it, like "ZIP". The sheet is 3.75rem wide, and wider only if the kind needs it, like "WWWWW".

**Icons** are drawn as lines in a box of 24 × 24, 1.75 wide, with straight ends and corners. They
are 1.125rem large, in the color of the text beside them. Two differ: the lock in a tag has
0.875rem, and the one of the drop field 2.75rem and the accent. They are in
`@internal/server/templates/icons.html` and hidden from screen readers.

## Motion & Micro-interaction

Hardly anything moves, and only to show where something comes from or how far it has got: the
panel slides in from the right by 2rem while it appears, and bars grow. Closing, buttons and
messages change at once. Nothing loops.

- Every movement is inside `prefers-reduced-motion: no-preference`.
- "Loading…" of a page appears only after half a second, because mostly the page is there
  before. The panel shows its own at once.
- A copy button says "✓" for 1.5 seconds. A notice at the lower edge stays for 10 seconds and
  does not move the focus.

## Voice & Content Strategy

- **Tone of voice:** precise, calm, polite. Whole sentences for explanations. No exclamation
  marks, no jokes, no praise for the product. Hungarian addresses the reader formally ("Ön").
- **Terminology:** the words of `@GLOSSARY.md`, with their capital letters in English: File,
  Upload, Owner, Recipient, Download Page, Direct Link, File Limits, Download Password. A
  "file" is what is on the User's device; a "File" is what DFS shares. The interface still
  writes "upload" with a small letter, and "account" once, to Disabled Users.
- **Capitalization:** sentence case everywhere, apart from those words.
- **Buttons** say what happens: "Save changes", "Delete for good", "Go on editing". Never "OK".
  In a table, the text can be short ("Link", "Settings"), but the name for screen readers is
  complete and has the filename.
- **Errors** say what has happened and what to do next. After something was saved only partly,
  they say which part. They never claim more than is known: "It is not certain whether the File
  Limits have been changed."
- **Empty lists** of Files and API Keys say so in one sentence. The list of Uploads is not there
  while it is empty.
- **Questions before a loss** name the thing and the consequence: "Delete “%s” for good? Its
  links will stop working."
- **Numbers and times** follow the language of the page, and times the time zone of the
  browser. Sizes have at most one decimal place ("8.6 GB"). The time that is left is rounded to
  one unit ("5 days left"), with the exact time below it.
- **What Recipients are not told:** when a File expires.

Every text exists in both languages, in `@internal/server/language.go`.

## Components

- **Buttons.** `button-main` is for the one thing that a page or panel is for, so there is one
  at a time. The exception is the drop field: if chosen files wait for the User, the button that
  starts them is a main button too. Everything else is a plain `button`. `button-bad` is for
  deleting. `button-link` looks like a link and is for small actions beside something, like
  "Discard" or "Generate password"; the one that deletes a File is in `bad`. All heights are
  the least ones, because a long text can need two lines: `control`, the same as for fields. Main
  buttons on a card and "Choose files" have `control-large`, those in the list of Uploads that do not
  look like links and those beside a link in the panel `control-small`. A disabled button or field is
  paler (`disabled`).
- **Fields.** Label above and, if there is one, the rule below in `small`. Check boxes and
  radio buttons are `check` large, in the accent, with their text beside them. After a mistake,
  the focus goes to the first field that has to be corrected, or to the message. A field marked
  with `aria-invalid` gets an edge and a frame of 2px in `bad`; the frame of the focus is in
  front of that.
- **Focus.** A frame of 3px in the accent with a gap of 2px, for everything that can be used
  with the keyboard. Never remove it. Only headings that a script brings the User to have none.
- **Drop field.** Dashed edge of 2px in the accent on `soft`. One line in it says what applies
  to new files and opens the fields to change that. While files are dragged over the page, a
  frame of 4px, wider than that of the focus, shows that they can be dropped.
- **Uploads.** One list with name, size, bar, state in words, and actions at the right.
- **Table of Files.** Name with a tag if its content is missing and one if it is protected, with
  space between them also when they wrap, size, upload time, expiry, Downloads, then "Link" and
  "Settings". Lines between the rows, no stripes.
- **Bars.** `bar` high, `bar-small` in the table. In the table they show what is **left**, so
  they get shorter, and turn to `bad` below 15%. The bar of a running Upload shows what the
  browser has sent, at most 99% until the server has confirmed the end. The one of an unfinished
  Upload shows what has arrived, and the one of the storage what is used. Those that only repeat
  a text are hidden from screen readers.
- **Tags.** For a state, never to click: a lock with "Password", "Expired", and "Content missing"
  for a Missing File. The panel says below the last one what that means. The buttons for the
  links stay, as for an Expired File: the links stay the same if they work again one day.
- **Panel.** A modal `<dialog>`. Facts and links first, then the settings, deletion last. One
  button saves everything, and all settings are locked while it does. It asks inside the panel,
  not in a window of the browser, before anything is lost.
- **Messages.** `error` stays until the next action. `notice` says that something is done.
  Both are announced to screen readers.
- **Download Page.** The file ticket has `xl` padding. The sheet sits `lg` to the left of the
  filename and size, separated vertically by `ticket-gap`. The size uses muted body text.
  The full-width button sits directly below the ticket with its label on the left and arrow
  on the right. When needed, the Download Password field and any error appear between the
  ticket and button. It works without JavaScript.

## Do's and Don'ts

- Do use the custom properties. Don't write a color, a size of text, a gap, a corner or the width of a
  line anywhere else in the stylesheet.
- Do check every change in light and dark, in both languages, and at 320, 390, 768 and 1360 px.
- Do try it with a very long filename, and with one that contains `<b>` or several spaces.
- Do keep the page usable while an Upload runs: nothing that is done often may leave the page.
- Keep copper for the file sheet. Don't add a second action colour or a second main button.
- Don't add shadows, round corners or a box around something that a line can divide.
- Don't center text, apart from that in buttons.
- Don't say anything only with a color, an icon or a bar.
- Don't use inline styles or scripts, or anything from another server. The content security
  policy refuses them. A script may set the width of a bar.
- Don't hide something on small screens that is there on large ones.
- Don't add a library for something that HTML and CSS can do.
