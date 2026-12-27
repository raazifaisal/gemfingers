"""Asks real Python for the answers that TestParityWithPython expects.

parity.txt holds snippets separated by blank lines. Each is the body of an async
function, like the code of an execute call, and ends with a "#=> " line: the repr
of the result, or "!" and the name of the exception. After adding a snippet, run
"python3 parity.py parity.txt" to write the answers. The test needs no Python.
"""
import ast
import asyncio
import json
import re
import sys
import warnings

warnings.simplefilter("ignore")


def answer(code):
    scope = {"json": json, "re": re}
    try:
        tree = ast.parse("async def main(): pass")
        tree.body[0].body = ast.parse(code).body
        exec(compile(tree, "snippet", "exec"), scope)
        return repr(asyncio.run(scope["main"]()))
    except SyntaxError:  # Go makes no difference between its kinds
        return "!SyntaxError"
    except Exception as err:
        return "!" + type(err).__name__


def main(path):
    with open(path, encoding="utf-8") as f:
        blocks = f.read().strip("\n").split("\n\n")
    with open(path, "w", encoding="utf-8") as f:
        for i, block in enumerate(blocks):
            code = block.split("\n#=> ")[0]
            f.write("\n" * (i > 0) + code + "\n#=> " + answer(code) + "\n")


main(sys.argv[1])
