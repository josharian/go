cmake_minimum_required(VERSION 3.10)
# CXX is unused but must be enabled: DynamoRIO's bundled
# DrMemoryFramework config reads CMAKE_CXX_SIZEOF_DATA_PTR.
project(spillcount C CXX)

find_package(DynamoRIO REQUIRED)

add_library(spillcount SHARED spillcount.c)
configure_DynamoRIO_client(spillcount)
use_DynamoRIO_extension(spillcount drmgr)
use_DynamoRIO_extension(spillcount drx)
