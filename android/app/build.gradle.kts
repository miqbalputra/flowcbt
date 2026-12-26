plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    id("org.jetbrains.kotlin.plugin.compose")
}

val flowcbtBaseUrl = (project.findProperty("flowcbtBaseUrl") as String?)
    ?: "https://flowcbt.129.226.92.76.sslip.io"

android {
    namespace = "id.flowcbt.exam"
    compileSdk = 35

    defaultConfig {
        applicationId = "id.flowcbt.exam"
        minSdk = 26
        targetSdk = 35
        versionCode = 1
        versionName = "1.0.0"
        buildConfigField("String", "FLOWCBT_BASE_URL", "\"$flowcbtBaseUrl\"")
    }

    buildTypes {
        debug {
            applicationIdSuffix = ".debug"
            versionNameSuffix = "-debug"
        }
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro",
            )
            // Signing release diisi lewat properties/env saat build rilis.
            val storePath = (project.findProperty("flowcbtReleaseStoreFile") as String?)
                ?: System.getenv("FLOWCBT_RELEASE_STORE_FILE")
            if (!storePath.isNullOrBlank()) {
                signingConfigs {
                    create("release") {
                        storeFile = file(storePath)
                        storePassword = (project.findProperty("flowcbtReleaseStorePassword") as String?)
                            ?: System.getenv("FLOWCBT_RELEASE_STORE_PASSWORD")
                        keyAlias = (project.findProperty("flowcbtReleaseKeyAlias") as String?)
                            ?: System.getenv("FLOWCBT_RELEASE_KEY_ALIAS")
                        keyPassword = (project.findProperty("flowcbtReleaseKeyPassword") as String?)
                            ?: System.getenv("FLOWCBT_RELEASE_KEY_PASSWORD")
                    }
                }
                signingConfig = signingConfigs.getByName("release")
            }
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }
    buildFeatures {
        compose = true
        buildConfig = true
    }
    packaging {
        resources.excludes += "/META-INF/{AL2.0,LGPL2.1}"
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.15.0")
    implementation("androidx.activity:activity-compose:1.9.3")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.8.7")
    implementation(platform("androidx.compose:compose-bom:2024.10.01"))
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.ui:ui-graphics")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.webkit:webkit:1.12.1")
}
