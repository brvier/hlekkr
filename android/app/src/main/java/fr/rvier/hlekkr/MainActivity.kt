package fr.rvier.hlekkr

import android.os.Bundle
import android.util.Log
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text

// Phase 0 experiment: call the gomobile-bound Go function that opens an
// SQLite database in the app's private directory, and show the result.
class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val result = mobilepoc.Mobilepoc.check(filesDir.absolutePath)
        Log.i("hlekkr-poc", result)
        setContent { MaterialTheme { Text("Go core: $result") } }
    }
}
