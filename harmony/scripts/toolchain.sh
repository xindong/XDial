# Source from the repository root. No download, signing or device access.
host=$(uname -s)
if [[ $host == Linux ]]; then
    ndk_host=linux-x86_64
    android_home=${ANDROID_HOME:-$HOME/Android/Sdk}
else
    ndk_host=darwin-x86_64
    android_home="$HOME/Library/Android/sdk"
fi
ndk=${ANDROID_NDK_HOME:-$android_home/ndk/27.1.12297006}
jni="$ndk/toolchains/llvm/prebuilt/$ndk_host/sysroot/usr/include/jni.h"
studio=${DEVECO:-/Applications/DevEco-Studio.app/Contents}
if [[ -n ${HARMONY_CLI_HOME:-} ]]; then
    tools=$HARMONY_CLI_HOME
    node="$tools/tool/node"
    export DEVECO_SDK_HOME="$tools/sdk"
    if [[ $host == Darwin ]]; then
        export JAVA_HOME="$tools/tool/jre.app/Contents/Home"
    else
        export JAVA_HOME="${JAVA_HOME:-$tools/tool/jre}"
    fi
    linter=("$tools/codelinter/index.js" "$DEVECO_SDK_HOME")
else
    tools="$studio/tools"
    node="$tools/node"
    export JAVA_HOME="$studio/jbr/Contents/Home" DEVECO_SDK_HOME="$studio/sdk"
    linter=("$studio/plugins/codelinter/run/index.js")
fi
export OHOS_SDK="${OHOS_SDK:-$DEVECO_SDK_HOME/default/openharmony}"
export PATH="$JAVA_HOME/bin:$node/bin:$tools/ohpm/bin:$tools/hvigor/bin:$PATH"
