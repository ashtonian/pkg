"""config and httpx judge a URL's query parameter by the same credential words.

Each module keeps its own table. config cannot import httpx/internal, and a Go
test is the wrong place to read the other module's source: the test cache does
not see files outside the test's module, so it would replay a stale pass, and
that source is absent from a module archive. This check reads both tables
instead. It fails when config's query-parameter words, credentialWords followed
by queryParamWords, are not httpx's credentialWords, in the same order, and
when a whole name in config's queryParamNames is not one of httpx's QueryParams.
"""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[1]
CONFIG = ROOT / "config/internal/credname/credname.go"
HTTPX = ROOT / "httpx/internal/credname/credname.go"


def table_opening(name):
    return rf"^var {name} = \[\.\.\.\]string\{{[^\n]*\n"


def string_table(source, name):
    """The strings of the Go array literal that source assigns to name."""
    literal = re.search(table_opening(name) + r"(.*?)^\}", source, re.M | re.S)
    if literal is None:
        raise ValueError(f"no [...]string table named {name}")
    code = "\n".join(line.split("//")[0] for line in literal[1].splitlines())
    return re.findall(r'"([^"]*)"', code)


def with_word(source, name, word):
    """source with word added to the table name, as an edit to one module would."""
    edited, count = re.subn(f"({table_opening(name)})", rf'\1\t"{word}",\n', source, count=1, flags=re.M)
    if count != 1:
        raise ValueError(f"no [...]string table named {name}")
    return edited


def query_word_differences(config_source, httpx_source):
    """What keeps config's query-parameter words from being httpx's credential words."""
    config = string_table(config_source, "credentialWords") + string_table(config_source, "queryParamWords")
    httpx = string_table(httpx_source, "credentialWords")
    differences = []
    for word in sorted(set(config) - set(httpx)):
        differences.append(f"{word}: in config's query-parameter words, not in httpx's credentialWords")
    for word in sorted(set(httpx) - set(config)):
        differences.append(f"{word}: in httpx's credentialWords, not in config's query-parameter words")
    if not differences and config != httpx:
        differences.append(f"the same words in another order: config {config}, httpx {httpx}")
    return differences


def whole_name_differences(config_source, httpx_source):
    """config's whole query-parameter names that httpx does not take for a credential's."""
    httpx = string_table(httpx_source, "QueryParams")
    return [f"{name}: in config's queryParamNames, not in httpx's QueryParams"
            for name in string_table(config_source, "queryParamNames") if name not in httpx]


class CredentialWords(unittest.TestCase):
    def test_config_and_httpx_judge_a_query_parameter_by_the_same_words(self):
        self.assertEqual(query_word_differences(CONFIG.read_text(), HTTPX.read_text()), [])

    def test_a_word_only_one_module_has_is_reported(self):
        config, httpx = CONFIG.read_text(), HTTPX.read_text()
        edits = {
            "config's field-name words": (with_word(config, "credentialWords", "nonce"), httpx),
            "config's query-parameter words": (with_word(config, "queryParamWords", "nonce"), httpx),
            "httpx's words": (config, with_word(httpx, "credentialWords", "nonce")),
        }
        for edited, (config_source, httpx_source) in edits.items():
            with self.subTest(edited=edited):
                differences = query_word_differences(config_source, httpx_source)
                self.assertEqual(len(differences), 1, differences)
                self.assertTrue(differences[0].startswith("nonce: "), differences)

    def test_the_same_words_in_another_order_are_reported(self):
        config, httpx = CONFIG.read_text(), HTTPX.read_text()
        moved = with_word(httpx.replace('"cookie",', "", 1), "credentialWords", "cookie")
        self.assertNotEqual(query_word_differences(config, moved), [])

    def test_config_whole_names_are_httpx_query_params(self):
        self.assertEqual(whole_name_differences(CONFIG.read_text(), HTTPX.read_text()), [])

    def test_a_whole_name_httpx_lacks_is_reported(self):
        config = with_word(CONFIG.read_text(), "queryParamNames", "state")
        self.assertEqual(whole_name_differences(config, HTTPX.read_text()),
                         ["state: in config's queryParamNames, not in httpx's QueryParams"])

    def test_a_table_is_read_without_its_comments(self):
        source = 'var words = [...]string{ //nolint:x // "not a word"\n\t"a", "b", // "nor this"\n\t"c",\n}\n'
        self.assertEqual(string_table(source, "words"), ["a", "b", "c"])
        with self.assertRaises(ValueError):
            string_table(source, "others")


if __name__ == "__main__":
    unittest.main()
