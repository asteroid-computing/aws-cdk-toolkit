---
paths:
  - "internal/diagnose/**"
---
# Diagnosis

- **The stopped ECS tasks an investigation shows are the failing service's own, those whose group is `service:<name>`, newest `StoppedAt` first, at most 3.**
  Because upstream falls back to the whole cluster's stopped tasks and takes the first listed, so in a shared cluster it reports another service's task, and its reason and logs, as this service's failure ([#58](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/58), [#251](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/251)).
- **An ECS service's container logs are read from 30 minutes before the failure to 2 minutes after it, and from 30 minutes ago to now only when the failure has no time.**
  Because upstream always reads the 30 minutes up to now, so a diagnosis run more than 30 minutes after the failure finds none of its logs ([#58](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/58), [#251](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/251)).
- **Log reads follow FilterLogEvents' next token for up to 10 pages, keeping the last 50 lines and counting the rest, and keep the pages read when a later page fails, with a debug message.**
  Because a page may be empty while more events remain, so upstream's single read can say no logs were found though they exist, and past 1000 events keeps the last of the oldest, while the pages read before a failure hold the logs upstream's one read would have shown ([#58](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/58), [#251](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/251)).
- **When a later page of a stack's ListStackResources fails, the CloudTrail investigation keeps the roles and functions of the pages read, besides those the operation's events name.**
  Because upstream reads every page in one call that fails as a whole, so a failure on a later page drops the roles and functions already read, and a role among them that made a failing call goes unmatched and the call unreported ([#58](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/58), [#253](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/253), [#226](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/226), [#267](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/267)).
