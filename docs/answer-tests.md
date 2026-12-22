# Answer tests

You know questions that argus must get right. Write them down once, and run them after every change: a new ontology, another model, a big import. You see which answers got worse.

![A dataset is run against a namespace. Every question is asked, checked for free, and graded by a model when that is needed.](diagrams/answer-tests.svg)

## Write down what is right

A dataset is a list of questions. Each question says what a right answer looks like, in one or more of these ways.

| What you write | Example | Needs a model |
| --- | --- | --- |
| Facts the answer must cite | Acme Corp, subscribes to, Summit | no |
| That argus should not know | Who founded Acme Corp? | no |
| A SPARQL query and its rows | all accounts on Summit | no |
| The expected answer in your words | Acme Corp is on Summit. | yes |
| What must hold for the answer | It names the day of the change. | yes |

The worst check decides. A question is only right when every check was graded and is right.

There are four ways to add questions: by hand on the **Answer tests** screen, from a CSV or JSON file, with **Save as test** under an answer on the Ask screen, or from a wrong answer that an agent reported and you accepted.

A CSV file names its columns in the first row. Only `question` is needed. The others are `answer`, `statements`, `facts`, `unknown`, `as_of`, `tags` and `about`. A fact is written as subject, property and value with bars between them.

```csv
question,answer,facts,unknown
Which plan is Acme Corp on?,Acme Corp is on Summit.,Acme Corp | subscribes to | Summit,
Who founded Acme Corp?,,,yes
```

## Run it

Choose a namespace and start. Each question is a job of its own, so a long run survives a restart. A run has a budget, 1 dollar unless you say otherwise. When it is spent, everything that needs a model is marked "not graded". If a model also writes the answers, the questions that are left are not asked. SPARQL checks go on.

A model that grades can be wrong. Give a result your own verdict and that one counts. The run also shows how often people agreed with the model.

## Compare two runs

Start a run with an earlier one to compare with. If a model took part and the verdict of a question changed, it is asked up to three times and the most frequent verdict counts, so one odd answer does not raise an alarm.

The comparison lists first what got worse. It refuses two runs that different models graded.

To try a risky change safely, [clone the namespace](cloning.md), change the clone, and run the same dataset against both.

## Who sees what

A dataset belongs to the tenant, not to one namespace. The answers come from a namespace, so they stay with the people who may ask there.

![Everybody in the tenant sees the dataset. A run, its answers and a question about one namespace are seen only by people who may ask in that namespace.](diagrams/answer-tests-sight.svg)

- You can only start a run on a namespace you may ask in.
- Runs and results on other namespaces do not show up for you, not in lists, in comparisons or as "last run".
- An expected answer can give something away too. A question can be marked as being about one namespace, and then only people who may ask there see it. The others see that a question is hidden. **Save as test** marks it by itself.
- Nobody can delete a dataset that has questions or runs hidden from them.

When a source is deleted, the stored answers that quoted it lose their words. Their verdicts stay.

## Change it

The service is `internal/answertests`, its contract `proto/argus/answertests/v1`. It asks through `Answerer`, runs queries through `Querier` and grades through `Grader`, three Go interfaces with core's own versions in `internal/rest/answertests.go` and `internal/answertests/judge.go`. The model that grades is the step `grade` of [the LLM Gateway](llm-gateway.md#choosing-a-model).
