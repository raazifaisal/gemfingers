package touch

import (
	"context"
	"os/exec"
)

// Works says whether this system has such a question at all.
const Works = true

// script asks with the policy 2: a finger, or the password of the account. It ends by
// itself before Ask does, also when this server has gone. why is an argument and never a
// part of the program.
const script = `ObjC.import('LocalAuthentication');
function run(argv) {
  const context = $.LAContext.alloc.init;
  let said = '';
  context.evaluatePolicyLocalizedReasonReply(2, argv[0], (ok, error) => {
    const code = error && !error.isNil() ? Number(error.code) : 0;
    said = ok && code === 0 ? 'yes' : 'no ' + code;
  });
  const end = Date.now() + 55000;
  while (!said && Date.now() < end) $.NSRunLoop.currentRunLoop.runUntilDate($.NSDate.dateWithTimeIntervalSinceNow(0.1));
  if (!said) context.invalidate;
  return said || 'no late';
}`

func ask(ctx context.Context, why string) error {
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", script, why).Output()
	return result(string(out), err)
}
