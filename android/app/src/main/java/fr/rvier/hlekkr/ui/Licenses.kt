package fr.rvier.hlekkr.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * The app's license and those of the components it contains: the asset
 * licenses.txt, written by the Notices task of app/build.gradle.kts.
 */
@Composable
fun LicensesScreen(onBack: () -> Unit) {
    val ctx = LocalContext.current
    val blocks by produceState<List<String>?>(null) {
        value = withContext(Dispatchers.IO) {
            ctx.assets.open("licenses.txt").bufferedReader().use { it.readText() }
                .split(Regex("""\n[ \t]*\n""")).filter { it.isNotBlank() }
        }
    }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        item { OutlinedButton(onClick = onBack) { Text(stringResource(R.string.back)) } }
        item { Text(stringResource(R.string.licenses_title), style = MaterialTheme.typography.headlineSmall) }
        items(blocks.orEmpty()) { Block(it) }
    }
}

@Composable
private fun Block(block: String) {
    val lines = block.trim('\n').lines()
    when {
        // A title, underlined with "=".
        lines.size == 2 && lines[1].matches(Regex("=+")) ->
            Text(lines[0], style = MaterialTheme.typography.titleLarge)
        // Components ("-- name"), under the title of their license ("== title").
        lines.all { it.startsWith("-- ") || it.startsWith("== ") } ->
            Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                lines.forEach {
                    if (it.startsWith("== ")) Text(it.drop(3), style = MaterialTheme.typography.titleSmall)
                    else Text(it.drop(3), style = MaterialTheme.typography.bodySmall)
                }
            }
        else -> Text(reflow(lines), style = MaterialTheme.typography.bodySmall)
    }
}

// Lines that start an item of their own rather than continue a sentence.
private val itemStart = Regex("""^(--|==|[-*•#]|\(\w{1,3}\)|\d+\.|https?://)""")

/** A block's lines, rejoined where the text was only wrapped at 80 columns. */
internal fun reflow(lines: List<String>): String {
    val out = StringBuilder()
    for (raw in lines) {
        val line = raw.trim()
        when {
            out.isEmpty() -> out.append(line)
            itemStart.containsMatchIn(line) -> out.append('\n').append(line)
            else -> out.append(' ').append(line)
        }
    }
    return out.toString()
}
