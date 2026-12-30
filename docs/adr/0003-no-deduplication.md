# No deduplication: one File, one link

Every upload is stored as a separate File with its own link, File Limits and Download Password, even if the content is identical to an existing File. Deduplication and several links per File were both rejected: they save little space at this scale, and would make deletion and expiry depend on other records sharing the same content.
