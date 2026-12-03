package com.xd.xdial.android;

final class InitialRecovery {
 private String failedPath;
 private boolean lostPath;

 void waitForChange(String path){failedPath=path;lostPath=path.isEmpty();}
 boolean waiting(){return failedPath!=null;}
 void cancel(){failedPath=null;lostPath=false;}
 boolean recovered(String path,boolean becameValidated){
  if(!waiting())return false;
  if(path.isEmpty()){lostPath=true;return false;}
  if(!lostPath&&!becameValidated&&path.equals(failedPath))return false;
  cancel();return true;
 }
}
