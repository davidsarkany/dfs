# Count downloads when they start, with a 24-hour window

A Download is counted once, when it starts, and opens a 24-hour Download Window in which the same Recipient can resume, retry or fetch in parallel parts without being counted again. We rejected counting on completion: behind Nginx the server only sees how much the proxy has taken, not what the Recipient received, and ranged requests have no clear end.

## Consequences

- The Recipient is recognised by a per-download identifier issued by the Download Page, or by a keyed fingerprint of the IP address on a Direct Link. The fingerprint is deleted after 24 hours.
- Opening a Direct Link counts at most once per IP address per 24 hours, not on every request.
- A File limited to one Download can be fetched several times by that same Recipient within the window.
- A File that expires can still be downloaded by Recipients whose window is open, so its content is removed only after the last window closes. Manual deletion takes effect immediately.
