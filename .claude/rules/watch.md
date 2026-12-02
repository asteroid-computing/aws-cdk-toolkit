---
paths:
  - "internal/watch/**"
  - "toolkit/watch.go"
---
# Watch

- **A watch action blocks until its context is done, and cancelling the context stops the run in progress.**
  Because the toolkit's actions leave no goroutine running after they return and stop when their context is cancelled, while upstream returns a watcher at once, whose dispose waits for the run in progress ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#278](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/278)).
- **A watch pattern with an extglob is refused with a toolkit error naming the pattern, before anything is produced.**
  Because stack patterns refuse extglobs, which picomatch matches and the port's glob matcher doesn't ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#278](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/278)).
- **An empty `Exclude` means the default excludes, `NoDefaultExcludes` means none, and the options' lists are copied.**
  Because Go callers shouldn't have to tell a nil slice from an empty one, which upstream's missing and empty lists are, and upstream appends to the caller's own lists, so a reused options value grows on every call ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#278](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/278)).
- **A host's error ends a watch with that error, whether the loop or a run sent the message.**
  Because a host's error fails any other action, while upstream reports it as one more failed run and goes on ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#278](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/278)).
- **A change to a file's mode alone is no change.**
  Because fsnotify reports every change of a file's attributes, such as those indexers and backup tools make, and a mode isn't an app's source, while chokidar reports a change for a file not read since it was last written ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#278](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/278)).
- **A file added to a directory already watched is reported 100 milliseconds later, and only if it is still there.**
  Because chokidar finds new files by reading their directory again, so an editor's temporary file, written and renamed over the file it saves, is gone before it is found, while fsnotify reports it at once, and reporting it would start a second run for one save ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#278](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/278)).
- **Symbolic links are reported as files and not followed.**
  Because following them, as chokidar does, needs a guard against cycles and watches outside the watch directory, for links that are rare in a CDK app's source ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#278](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/278)).
- **A watch deployment's CloudFormation calls carry the user agent `cdk-watch/hotswap-on`, or `cdk-watch/hotswap-off` when the method isn't a hotswap.**
  Because upstream's token at the pin is `aws-cdk/watch#hotswap-on|off` user-agent metadata, which would count the port's use as the CDK CLI's, while `cdk-watch`, upstream's token before 1.46.0, keeps the form of the port's other tokens and claims nothing that isn't the port's ([#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94), [#279](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/279)).
