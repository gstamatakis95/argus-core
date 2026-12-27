# Answer tests

You know questions that argus must get right. Write them down once, and run them after every change: a new ontology, another model, a big import. You see which answers got worse.

<picture><source media="(max-width: 1199px)" srcset="diagrams/answer-tests-phone.svg">
<img src="diagrams/answer-tests.svg" alt="A dataset is run against a namespace. Every question is asked, checked for free, and graded by a model when that is needed."></picture>

## Write down what is right

A dataset is a list of questions. Each question says what a right answer looks like, in one or more of these ways.

| What you write | Example | Needs a model |
| --- | --- | --- |
| Facts the answer must cite | Acme Corp, subscribes to, Summit | no |
| That argus should not know | Who founded Acme Corp? | no |
| A SPARQL query and its rows | all accounts on Summit | no |
| The expected answer in your words | Acme Corp is on Summit. | yes |
| What must hold for the answer | It names the day of the change. | yes |

A cited value with a digit has to be written as you wrote it, apart from upper case, spaces and the commas of thousands: `1,200` is `1200`, but `1/2` is not `12` and `$100` is not `€100`. Values without a digit may differ in their signs as well.

The worst check decides. A question is only right when every check was graded and is right.

There are four ways to add questions: by hand on the **Answer tests** screen, from a CSV or JSON file, with **Save as test** under an answer on the Ask screen, or from a wrong answer that an agent reported and you accepted.

A CSV file names its columns in the first row. Only `question` is needed. The others are `answer`, `statements`, `facts`, `unknown`, `as_of`, `tags` and `about`. A fact is written as subject, property and value with bars between them.

```csv
question,answer,facts,unknown
Which plan is Acme Corp on?,Acme Corp is on Summit.,Acme Corp | subscribes to | Summit,
Who founded Acme Corp?,,,yes
```

## Run it

Choose a namespace and start. Each question is a job of its own, so a long run survives a restart. A run has a budget, 1 dollar unless you say otherwise. When it is spent, argus words its answers by rules, the free checks go on and the rest is marked "not graded". A call to a model that is already under way is still paid, so a run can end slightly above its budget.

Questions are asked in the plain way. A run over the API can also carry `ask`, the [options of a question](ask-and-search.md#reflect), such as Reflect or passages only. Start one run with them and one without, and compare the two. For old documents, set `today` in it to a day of their time, so that "how long ago" is counted from there.

A model that grades can be wrong. Give a result your own verdict and that one counts. The run also shows how many of the model's verdicts people changed.

## Compare two runs

Start a run with an earlier one to compare with. If a model took part and the verdict of a question changed, it is asked up to three times and the most frequent verdict counts, so one odd answer does not raise an alarm.

The comparison lists first what got worse. It refuses two runs that different models graded.

To try a risky change safely, [clone the namespace](cloning.md), change the clone, and run the same dataset against both.

## Who sees what

A dataset belongs to the tenant, not to one namespace. The answers come from a namespace, so they stay with the people who may ask there.

<picture><source media="(max-width: 1199px)" srcset="diagrams/answer-tests-sight-phone.svg">
<img src="diagrams/answer-tests-sight.svg" alt="Everybody in the tenant sees the dataset. A run, its answers and a question about one namespace are seen only by people who may ask in that namespace."></picture>

- You can only start a run on a namespace you may ask in.
- Runs and results on other namespaces do not show up for you, not in lists, in comparisons or as "last run".
- An expected answer can give something away too. A question can be marked as being about one namespace, and then only people who may ask there see it. The others see that a question is hidden. **Save as test** marks it by itself.
- Nobody can delete a dataset that has questions, runs or results hidden from them.
- Whoever may review in one namespace can write questions. To stop a run or correct a verdict you must be allowed to review in the namespace it ran on.

When a source is deleted, the stored answers that quoted it lose their words. Their verdicts stay. The questions stay too, because they are your own words. That includes an expected answer you took over with **Save as test**, so change it when it repeats something from a deleted source.

## Change it

The service is `internal/answertests`, its contract `proto/argus/answertests/v1`. It asks through `Answerer`, runs queries through `Querier` and grades through `Grader`, three Go interfaces with core's own versions in `internal/core/answertests.go` and `internal/answertests/judge.go`. The model that grades is the step `grade` of [the LLM Gateway](llm-gateway.md#choosing-a-model).
