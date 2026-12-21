# Credits

The `pig-tern` Piglet and its frontend member are original work by Michael Kinsy (MIT, see the repository [LICENSE](../../LICENSE)). The member contains no copied source. It **depends on** and links Stencil's official Go SDK for the Tern Surface Protocol:

- **Tern Go SDK**, `github.com/stencil-hq/tern/sdk/go/tern` **v1.0.1** (tag `sdk/go/tern/v1.0.1`, commit `e7f8ef39ec36463e5a1c3f9675108e52e11e5ccd` of 2026-12-21 in Tern's repository, which now holds the SDK; the standalone tern-sdk repository is archived), © Stencil Labs, Inc., licensed under the **MIT License** ([licenses/tern-sdk-LICENSE](licenses/tern-sdk-LICENSE), unmodified). <https://github.com/stencil-hq/tern/tree/main/sdk/go/tern>. It is used unmodified. Its requirements (`golang.org/x/sys`, `golang.org/x/term`, `golang.org/x/text`, BSD-3-Clause, The Go Authors) are recorded in `frontend/go.mod` and `go.sum`. A Piglet Binary that fuses this member redistributes tern-sdk, so the MIT text must travel with it.
