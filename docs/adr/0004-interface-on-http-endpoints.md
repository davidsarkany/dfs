# The web interface works through HTTP endpoints

Everything that a signed-in User can do is an endpoint with JSON under `/api/v1/`, and the pages of the web interface use nothing else: the server sends their frame with texts but no data, and a script fills it. So another interface can take the place of this one without a change in the server, and scripts with an API Key will use the same endpoints. We rejected pages that the server renders with data, with forms that it answers with another page, because every action would then need a second way in for scripts, and every new look a change in the server. We also rejected a framework and npm: plain modules in the browser are enough for these pages.

## Consequences

- All rules are in the server. The interface only repeats some of them to explain a mistake before a password is lost.
- JavaScript is required for signing in and for everything after that. The exception is what Recipients see: the Download Page, Direct Links and "not available" are rendered by the server and work without JavaScript.
- All errors have the same form: a stable code for programs and a text in the language of the browser. Signed out is an error too, which leads the page to the sign-in page.
- The frame of a page is the same for everybody, so it says nothing about whether something exists. For Users who are not Admins, the endpoints about Users answer like an address that does not exist.
- A page that is still open from before this change must be reloaded. An unfinished Upload can then go on.
