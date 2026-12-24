# Numbers, codes and ids

Chats and tickets are full of names such as `#incident-123`, `ORD-5512` or `payments-7f9c4-x2k`. Loaded by the thousand, they would bury the few things people care about. Argus treats such a name as a **reference**: one of many things of a class. *Incident* is the class, and `#incident-123` is one incident.

There is nothing to set up. A reference is told by its shape and by how many like it there are, so incidents, orders, devices and pods all work the same way.

<picture><source media="(max-width: 1199px)" srcset="diagrams/ref-kinds-phone.svg">
<img src="diagrams/ref-kinds.svg" alt="Two ways to write incident 123 become one Incident, incident 124 is another, a device with a code is a Device, and a trace id that nobody talks about stays text."></picture>

## What happens to a reference

| Step | What Argus does |
| --- | --- |
| Which class | The word before the number names the class when it is a class or type already, or when at least three references in two documents share it. A reference never becomes a class itself |
| Which thing | `INC-123`, `#incident-123` and `incident 123` are one incident. A different number or code is always a different thing |
| Is it a thing at all | A random code without a class and without facts, such as a trace id or a commit hash, stays a value in the text. Search still finds it |

Threads about the same incident meet at that incident, so its facts come together from all of them.

## Many of them on the screen

From twelve references of one kind in a class, the workbench shows them as one row in **Entities** and one node in **Graph**.

<picture><source media="(max-width: 1199px)" srcset="diagrams/ref-fold-phone.svg">
<img src="diagrams/ref-fold.svg" alt="340 stored incidents that affect Checkout are drawn as one node called Incident (340), linked to Checkout."></picture>

![The node of forty incidents, with what they are linked to](img/workbench/graph-folded.png)

- **Click the node** to see what its things are linked to most. **Double-click it** to draw them one by one.
- **Open the class** in Entities to see what its things share, and a few words on what each one is about.
- **Focus on an entity** with a handful of incidents, and they are drawn one by one.
- **Type a number** in the filter, and that one is found.

Over the API nothing is folded unless you ask for it with `fold=true` on `/ui/entities` and `/ui/instances/graph`.

## What it does not do

- A code without a word before it, such as `48213` alone, joins no incident. Nothing says what it is.
- Two classes that both use bare numbers stay apart, even when the numbers are equal.
- The rules hold for what is read from now on. A graph that was filled before keeps its entities until its documents are read again.

The suite `references` measures all of this on an invented chat, see [the benchmarks](../benchmarks/README.md).
