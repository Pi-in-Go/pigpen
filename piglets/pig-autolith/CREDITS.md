# Credits

Autolith by Lambda Symbolics, autolith.rocks; no endorsement implied.

[Autolith](https://autolith.rocks) is a self-modifying Common Lisp coding agent by Lambda Symbolics OÜ
(<https://github.com/lambda-symbolics/autolith>, ISC licence, copyright (c) 2026 Lambda Symbolics OÜ; target tag v0.85.0, commit
`cac1dc15ef9a641b908c97a39a707e37dd6460ee`, with backward compatibility for v0.67.66 at commit
`e5ac4659a983569d6596978ead27bd09a7cf3839`). This Piglet is independent of Lambda Symbolics and of Autolith's authors: it is
not endorsed by them and implies no partnership.

No Autolith code, text or art is copied into this repository or into a Piglet Binary. The `autolith-bridge` extension is
original work by Michael Kinsy (MIT, see the repository [LICENSE](../../LICENSE)). It only runs the `autolith` program
(`autolith --permissions M` with a scripted prompt on 0.68.0+, `autolith run-job` on < 0.68.0, and before 0.67.47
`autolith --detached` and `autolith localgroup`) that the user installs separately, and reads the S-expression events and
files that program writes.

The extension builds on PiG's Common Lisp SDK (`extensions/sdk-lisp`), which PiG stages into the image it builds.
