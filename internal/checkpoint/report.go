package checkpoint

import (
	"fmt"
	"slices"
	"strings"
)

const maxNames = 20

// Overview is the text of a list, for Gemini and for the terminal. It shows the
// newest checkpoints and says what no checkpoint holds.
func Overview(workspace string, list []Checkpoint, skipped []Skip, limit int) string {
	var b strings.Builder
	var onlyGit []string
	list = slices.DeleteFunc(slices.Clone(list), func(item Checkpoint) bool {
		if item.OnlyGit {
			onlyGit = append(onlyGit, fmt.Sprintf("%d (%s)", item.ID, item.Time.Format("2006-01-02")))
		}
		return item.OnlyGit
	})
	stopped := slices.ContainsFunc(skipped, func(skip Skip) bool { return skip.Path == anyChange })
	if len(list) == 0 {
		fmt.Fprintf(&b, "No checkpoints yet for %s, so nothing is saved.\n", workspace)
		if !stopped {
			b.WriteString("The server makes the first one before the first change.\n")
		}
	} else {
		fmt.Fprintf(&b, "%d checkpoint(s) of %s, newest first. Each one holds the files from just before the named action. When nothing changed since the newest one, an action gets no checkpoint of its own.\n", len(list), workspace)
	}
	for i, item := range list {
		if i == limit {
			fmt.Fprintf(&b, "... and %d older\n", len(list)-limit)
			break
		}
		holds := fmt.Sprintf("%d files, %d changed since the one before", item.Files, item.Changed)
		if item.Only != "" {
			holds = "only " + item.Only + ", because the workspace was too large"
		}
		fmt.Fprintf(&b, "%d  %s  %s  (%s)\n", item.ID, item.Time.Format("2006-01-02 15:04:05"), item.Reason, holds)
		if item.Partial {
			b.WriteString("      only a part of the files: the workspace was over its limit\n")
		}
		if item.Last != "" && item.Last != item.Reason {
			fmt.Fprintf(&b, "      last action that started from it: %s\n", oneLine(item.Last, 200))
		}
	}
	b.WriteString("\n" + NotSaved(skipped))
	if !stopped {
		b.WriteString("What a background command changes later goes into the checkpoint of the next action.\n")
	}
	b.WriteString("Git folders (.git) are kept apart: with branches, stashes, and staged files. A restore brings one back when it is missing, damaged, or named by its path, for example \".git\".\n")
	if len(onlyGit) > 0 {
		fmt.Fprintf(&b, "Deleted checkpoints whose .git is still saved, because it can have commits that later ones do not have: %s. Restore it by its path.\n", nameList(onlyGit))
	}
	return b.String()
}

// whyGone does not claim that no checkpoint has the file: one of them can hold
// an older version, from before it was too large, for example.
const whyGone = "gone now, and left out of at least one checkpoint"

// NotSaved says which parts of the workspace a restore cannot bring back.
func NotSaved(skipped []Skip) string {
	var now, lost []Skip
	for _, skip := range skipped {
		if skip.Why == whyGone {
			lost = append(lost, skip)
		} else {
			now = append(now, skip)
		}
	}
	text := "A checkpoint made now would hold every file of the workspace, except .DS_Store files.\n"
	if len(now) > 0 {
		text = "NOT saved now, so a restore can bring these back only if an older checkpoint holds them:\n" + skipText(now)
	}
	if len(lost) > 0 {
		text += "Also look at these:\n" + skipText(lost)
	}
	return text
}

func skipText(skipped []Skip) string {
	var order []string
	byWhy := map[string][]string{}
	for _, skip := range skipped {
		if byWhy[skip.Why] == nil {
			order = append(order, skip.Why)
		}
		byWhy[skip.Why] = append(byWhy[skip.Why], skip.Path)
	}
	var b strings.Builder
	for _, why := range order {
		fmt.Fprintf(&b, "- %s: %s\n", oneLine(why, 600), nameList(byWhy[why])) // The reason can hold a file name.
	}
	return b.String()
}

func nameList(names []string) string {
	shown := make([]string, 0, maxNames)
	for _, name := range names[:min(len(names), maxNames)] {
		shown = append(shown, oneLine(name, 200))
	}
	text := strings.Join(shown, ", ")
	if extra := len(names) - maxNames; extra > 0 {
		text += fmt.Sprintf(", and %d more", extra)
	}
	return text
}

// String says what a restore did and how to undo it.
func (r Result) String() string {
	var b strings.Builder
	for _, text := range r.Git {
		b.WriteString(text + "\n")
	}
	if r.Limit != "" {
		b.WriteString(overLimit(r.Limit, "looked at") + "\n")
	}
	if len(r.Restored)+len(r.Deleted)+len(r.Git)+len(r.Folders)+len(r.Rights) == 0 {
		if len(r.Kept)+len(r.Gone)+len(r.Unknown)+len(r.Left)+len(r.Secrets) == 0 {
			b.WriteString("Nothing to restore: these files are already as they were.\n")
		} else {
			b.WriteString("Nothing was restored.\n")
		}
	}
	if len(r.Restored) > 0 {
		fmt.Fprintf(&b, "Restored %d file(s): %s\n", len(r.Restored), nameList(r.Restored))
	}
	if len(r.Folders) > 0 {
		fmt.Fprintf(&b, "Made %d empty folder(s) again: %s\n", len(r.Folders), nameList(r.Folders))
	}
	if len(r.Rights) > 0 {
		fmt.Fprintf(&b, "Put back the rights of %d: %s\n", len(r.Rights), nameList(r.Rights))
	}
	if len(r.Unlocked) > 0 {
		fmt.Fprintf(&b, "Your own rights were missing here, so they were added first: %s\n", nameList(r.Unlocked))
	}
	if len(r.Deleted) > 0 {
		fmt.Fprintf(&b, "Deleted %d: %s\n", len(r.Deleted), nameList(r.Deleted))
	}
	if len(r.New) > 0 {
		fmt.Fprintf(&b, "Left alone, because they are newer than the checkpoint: %s. To delete them too, restore again with DeleteNew true (on the command line: --delete-new).\n", nameList(r.New))
	}
	if len(r.Secrets) > 0 {
		fmt.Fprintf(&b, "Left alone, because they hold secrets and the project ignores them: %s. To restore or delete such a file too, name exactly this file in Paths.\n", nameList(r.Secrets))
	}
	if len(r.Kept) > 0 {
		b.WriteString("Not restored:\n" + skipText(r.Kept))
	}
	if len(r.Gone) > 0 {
		b.WriteString("Not restored, because they are gone now and were left out of at least one checkpoint:\n" + skipText(r.Gone))
	}
	b.WriteString(r.outside("restored"))
	if r.NoRights {
		b.WriteString("The checkpoint does not hold the rights of files and the empty folders. A file that was gone is readable only for you now.\n")
	}
	if r.Unlisted > 0 {
		fmt.Fprintf(&b, "The checkpoint left out %d more files or folders that it does not name.\n", r.Unlisted)
	}
	if r.Partial {
		b.WriteString("The checkpoint holds only a part of the files, because the workspace was over its limit. The other files were left alone.\n")
	}
	if len(r.GitLeft) > 0 {
		fmt.Fprintf(&b, "Left as it is: %s. If Git does not work, or to bring back its older state, restore it by its path.\n", nameList(r.GitLeft))
	}
	if len(r.Restored)+len(r.Deleted) > 0 || len(r.Git) == 0 { // The text for a .git folder says how to undo it.
		fmt.Fprintf(&b, "To undo this restore, restore checkpoint %d.\n", r.Undo)
	}
	return b.String()
}

// outside names what a restore or a comparison did not look at.
func (r Result) outside(done string) string {
	var b strings.Builder
	if len(r.Left) > 0 {
		b.WriteString("Not " + done + ", because a checkpoint left these out:\n" + skipText(r.Left))
	}
	if len(r.Unknown) > 0 {
		fmt.Fprintf(&b, "The checkpoint holds nothing with these names (look at the spelling, also at upper and lower case): %s\n", nameList(r.Unknown))
	}
	return b.String()
}

// overLimit says what a restore or a comparison leaves out when the workspace
// is too large.
func overLimit(limit, done string) string {
	return "Only files that a checkpoint holds were " + done + ". Newer files were left alone and are not saved. " + limit
}
