# A plan that quotes plans

**Spec:** `docs/superpowers/specs/2026-12-22-feedback-batch-1-design.md`

`check-plan` and the flow board both read this file, and `fences.json` holds
the stories each must find. A heading numbered 9 or up is quoted code: one read
as a story, or a story missed, is a fence read wrongly.

## Story 1: A longer fence holds a shorter one

- **Developer:** intermediate-dev
- **Files:** `a.md`
- **Interfaces:** none
- **Verify:** `go test ./flow/`

### Task 1.1: A longer fence holds a shorter one

Write the guide:

````markdown
## Story 91: before the inner block
### Task 91.1: quoted

```go
## Story 91: in the inner block
```

## Story 91: after the inner block
### Task 91.2: quoted
````

## Story 2: Tildes inside backticks

- **Developer:** intermediate-dev
- **Files:** `b.md`
- **Interfaces:** none
- **Verify:** `go test ./flow/`

### Task 2.1: Tildes inside backticks

```markdown
~~~
## Story 92: between tildes
### Task 92.1: quoted
~~~
```

## Story 3: An opener is no closer

- **Developer:** intermediate-dev
- **Files:** `c.md`
- **Interfaces:** none
- **Verify:** `go test ./flow/`

### Task 3.1: An opener is no closer

```text
```rust
## Story 93: after a line with an info string
### Task 93.1: quoted
```

## Story 4: A block in a list

- **Developer:** intermediate-dev
- **Files:** `d.md`
- **Interfaces:** none
- **Verify:** `go test ./flow/`

### Task 4.1: A block in a list

1. Write the file:

    ```markdown
## Story 94: in an indented block
### Task 94.1: quoted
    ```

## Story 5: Closers that look odd, and one that is none

- **Developer:** intermediate-dev
- **Files:** `e.py`
- **Interfaces:** none
- **Verify:** `go test ./flow/`

### Task 5.1: Closers that look odd, and one that is none

~~~markdown
## Story 96: closed by a longer fence
### Task 96.1: quoted
~~~~~   

```python
PLAN = """
    ```
## Story 95: after a fence inside a string
### Task 95.1: quoted
"""
```

## Story 6: The last story

- **Developer:** intermediate-dev
- **Files:** `f.md`
- **Interfaces:** none
- **Verify:** `go test ./flow/`

### Task 6.1: The last story

```text
plain
```
