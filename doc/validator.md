# Validation

A value reaches readers only after its type and the validators accepted the whole
state it would make. Every change is such a publication: a load of the file, the
environment or the command line, bound flags, a watcher's reload, `Set`,
`SetSource`, `SetAll`, `Reset`, `ResetSource`, `SetPrecedence`, `SetLoadOptions`,
a registration, `Unregister` and `SetTemplate`. A refused one returns the error
and leaves the prior state.

## What is checked, in order

1. Each admitted value against its path's default type: overflow, a fractional
   integer, a non-finite float, text that is no duration, time, address or URL,
   a bare number for a duration and a file's value of another TOML type are
   refused. An untyped nil default leaves the type open.
2. The required paths, once Build has run: `RegisterRequired` and
   `required:"true"` fields must be set by a source that outranks the defaults,
   even to the default's value. A Config made by `New` checks them only in
   `Validate()`; `Validate(paths...)` checks the paths it names.
3. The typed validators, `func(*T) error`, on a struct decoded from the state.
4. The other validators, a `ValidatorFunc`, each on a Config that answers for
   the state to publish alone (`Get`, `GetSource`, `SourceOf`, `AsStruct`,
   `Document`, `UnknownKeys`) and is dropped after the call.

## Validators

The Builder installs them (`WithValidator`, `WithTypedValidator`) and they stay
with the Config and its clones.

- A validator may read the Config it belongs to, which still holds the prior
  state. It must not change it: a `Set`, a load or a `GetTypedWithDefault` of an
  unregistered path from inside a validator waits for good.
- Its error refuses the change and comes back as worded, unprefixed, matching
  `ErrValidation`; `errors.Unwrap` gives the validator's own error.
- To name what it refuses it returns a `*KeyError{Path, Err}`, or several joined
  with `errors.Join`. `Upgrade` resets those paths, an open table's key alone
  where Path names one (`keys."/"`); a refusal that names none fails it.
- `Upgrade` and `Persist` also run the validators, on a document's values over
  the defaults: without the required paths, without the other sources' values,
  and under no Config lock, so possibly beside a publication's call. A validator
  therefore guards what it shares. One that passes only with a value another
  source gives fails `Persist`; naming by a `KeyError` a path the document holds,
  it has `Upgrade` reset that path and `WriteUpgrade` remove it from the file, and
  any other refusal fails both.
- `Persist` and `WriteUpgrade` run them inside `Update`: a validator must not call
  `Update`, `Save`, `SaveSource`, `Persist` or `WriteUpgrade` of any Config, which
  waits for good.
- `Clone().Set(...)` answers whether a change would pass without making it.

```go
func portRule(c *config.Config) error {
	port, err := config.GetTyped[int64](c, "server.port")
	if err != nil {
		return err
	}
	if port < 1024 {
		return &config.KeyError{Path: "server.port", Err: errors.New("must be 1024 or above")}
	}
	return nil
}
```

## Helpers

Port, Positive, NonNegative, URLPath, OneOf, Range and NonEmpty check one value.
Those that need more of the standard library are packages of their own, so
that a program without them links none of it:

- `config/address`: `address.IP`, `address.IPv4` and `address.IPv6`, which
  accept the empty and the unspecified address (`address.IPv4Any`,
  `address.IPv6Any`).
- `config/pattern`: `pattern.Match(expr)`, which compiles its expression when
  made and panics on an invalid one.

An error of any of them quotes the string it echoes, control runes escaped.
