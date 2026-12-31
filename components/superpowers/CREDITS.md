# Credits

The Skills in this Package are **obra/superpowers**, https://github.com/obra/superpowers, by **Jesse Vincent**
(MIT, Copyright (c) 2025 Jesse Vincent), at release v7.1.0, commit `522986dabe61efd8bee711a6ffe30df679cf6195`.

- The unmodified `skills/` tree and the license are kept in [`port/oracle/`](port/oracle) (license at
  [`port/oracle/LICENSE`](port/oracle/LICENSE)).
- [`port/ADAPTATIONS.md`](port/ADAPTATIONS.md) records every change: the Skills take the `pigpen-superpowers-`
  prefix on `name` and directory (Pigpen's Skill gate), and the 56 references of the form `superpowers:<skill>` name
  the renamed Skills. [`port/adapt.py`](port/adapt.py) makes the change from the original and nothing else.
- The adaptation (the script, the Package files) is by Michael Kinsy, MIT. Superpowers is Jesse Vincent's work; the
  method, the wording and every Skill belong to him and the contributors of the repository.
- `extensions/superpowers` is a Go port, by Michael Kinsy (MIT), of the original's `.pi/extensions/superpowers.ts`
  (Jesse Vincent, MIT), which is kept byte for byte in [`port/oracle/.pi/extensions/superpowers.ts`](port/oracle/.pi/extensions/superpowers.ts)
  with its test. The text of the Pi tool mapping it injects is the original's.
- `extensions/superpowers-tools` ports the original's Node helpers (`skills/brainstorming/scripts/*`,
  `skills/writing-skills/render-graphs.js`), kept byte for byte in [`port/oracle/skills/`](port/oracle/skills).
- Not included, and said so in `port/ADAPTATIONS.md`: the hooks and the other harness manifests.
