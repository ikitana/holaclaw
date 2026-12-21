#### An agent can work on the files it is sent

A PDF, a voice note or a photo someone sends used to reach the agent only as
a description, a transcript or a one-line stub. With the new `attachment`
tools the agent copies the file into the conversation's scratch folder and
works on it there: `exec` can convert it, `files.read` can read it and
`attach` can send the result back.

Add `"attachment"` to the `tools` of an agent that should have them. An agent
only sees the files sent by the person, or in the room, it is talking to.
