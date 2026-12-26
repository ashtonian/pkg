---
name: Defect
about: Something does not do what its documentation says, or fails when it should not
labels: bug
---

<!--
Report a vulnerability in private instead:
https://github.com/ashtonian/pkg/security/policy

Say here, in a paragraph or two, what goes wrong and what it costs the caller.
Name the module and the version or commit you saw it on.
-->

## Today

<!-- What happens, and the lines that do it (`module/file.go:12-20`). -->

## Reproduce

<!-- A test or program that needs only the standard library and the module. -->

```go
```

<!-- What it prints. -->

```
```

## Proposed change

<!-- The change to the code, its tests and its docs. -->

## Keep working

<!-- Behaviour near the defect that the fix must leave as it is. -->

-

## Done when

<!-- What a reviewer can check. -->

-

## Work

<!-- The maintainer fills in what you leave empty. -->

- **Triage:** <!-- priority, impact and size, with the reason for each -->
- **Start:** <!-- ready, or what it waits on -->
- **Order:** <!-- the tickets it follows or shares files with, or none -->
- **Tests:** <!-- the file the regression test goes in, and its build tag -->
- **Commit:** <!-- `fix(module)`, or the type and scope that fit -->
- **Check:** <!-- the make targets to run while iterating -->
