# To do

- Save keeps the loaded comments only as a preamble, losing their positions. toml's
  `Document` edits a file in place, each comment where it stands: Save could set the
  registered paths in the loaded document instead of marshalling anew.
